//Package meta 元数据层（设计 §7）：SQLite（modernc 纯 Go，Windows 免 cgo）五表模型
//
//files / tombstones / events / sync_log / peers 取代旧 .fp JSON + FPS cmap + 三把锁体系。
//零人工维护：启动自动建表、自动 schema 演进、自动 .fp 导入与扫目录重建（rebuild.go）；
//WAL 模式 + busy_timeout 支撑多进程共享同一根目录（ismart 生产现状）。
package meta

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

//文件状态
const (
	StatusActive   = 0 //工作区
	StatusArchived = 1 //归档区
	StatusRecycled = 2 //回收站
)

//文件模式
const (
	ModeSct = 0 //零散（含存量区）
	ModeVer = 1 //版本
	ModeRef = 2 //标识
)

//Meta 元数据库
type Meta struct {
	db *sql.DB

	touchMu sync.Mutex
	touches map[string]int64 //path → atime（内存touch缓存，30s批量落库）
}

//Open 打开/初始化元数据库（dbPath 为 nfs.db 文件路径）
//
//损坏自愈（§12.2）：打开/建表失败且错误呈损坏特征（非库文件/格式坏）时备份
//损坏文件（保留最近2份 nfs.db.corrupt.<nano>）后重建空库；瞬时错误（busy/locked/
//磁盘满/AV 占用——多进程共享根目录的现实场景）原样上抛，绝不把健康库隔离成空库。
func Open(dbPath string) (*Meta, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0755); err != nil {
		return nil, fmt.Errorf("创建元数据目录失败(%s):%w", filepath.Dir(dbPath), err)
	}
	m := &Meta{touches: make(map[string]int64)}
	db, err := openAndInit(dbPath)
	if err != nil {
		//仅当文件确实存在且错误呈损坏特征时才隔离重建：误把 busy/locked 当损坏
		//会连 -wal 一起改名，墓碑/水位/对端确认全灭且对集群不可见
		if _, serr := os.Stat(dbPath); serr == nil && looksCorrupt(err) {
			backupCorrupt(dbPath)
			db, err = openAndInit(dbPath)
		}
		if err != nil {
			return nil, fmt.Errorf("打开元数据库失败(%s):%w", dbPath, err)
		}
	}
	m.db = db
	return m, nil
}

//openAndInit 打开并建表（建表失败同样可能源于库损坏：首查即读头/页）
func openAndInit(dbPath string) (*sql.DB, error) {
	db, err := openDB(dbPath)
	if err != nil {
		return nil, err
	}
	m := &Meta{db: db}
	if err := m.initSchema(); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

//looksCorrupt 错误是否呈库损坏特征（modernc/sqlite 错误文本含状态码与描述）
func looksCorrupt(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "not a database") ||
		strings.Contains(msg, "malformed") ||
		strings.Contains(msg, "corrupt")
}

func openDB(dbPath string) (*sql.DB, error) {
	dsn := "file:" + filepath.ToSlash(dbPath) +
		"?_pragma=busy_timeout(10000)" +
		"&_pragma=journal_mode(WAL)" +
		"&_pragma=synchronous(NORMAL)" +
		"&_pragma=foreign_keys(0)" +
		"&_pragma=wal_autocheckpoint(400)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(8)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

//backupCorrupt 备份损坏的库文件（保留最近2份），文件名含纳秒时间戳避免覆盖
func backupCorrupt(dbPath string) {
	suffix := fmt.Sprintf(".corrupt.%d", time.Now().UnixNano())
	for _, p := range []string{dbPath, dbPath + "-wal", dbPath + "-shm"} {
		if _, err := os.Stat(p); err == nil {
			os.Rename(p, p+suffix)
		}
	}
	//清理过期备份（保留最近2份，按文件名字典序≈时间序，越新后缀越大）
	dir := filepath.Dir(dbPath)
	base := filepath.Base(dbPath)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var corrupts []string
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() && len(name) > len(base)+8 && name[:len(base)] == base && name[len(base):len(base)+8] == ".corrupt" {
			corrupts = append(corrupts, filepath.Join(dir, name))
		}
	}
	if n := len(corrupts); n > 2 {
		sort.Strings(corrupts)
		for _, p := range corrupts[:n-2] {
			os.Remove(p)
		}
	}
}

func (m *Meta) initSchema() error {
	for _, ddl := range schemaDDL {
		if _, err := m.db.Exec(ddl); err != nil {
			return fmt.Errorf("exec %q: %w", ddl[:40], err)
		}
	}
	return nil
}

//Close 关闭（先落盘 touch 缓存）
func (m *Meta) Close() error {
	m.FlushTouches()
	return m.db.Close()
}

//runner 事务/连接统一执行面
type runner interface {
	Exec(query string, args ...interface{}) (sql.Result, error)
	QueryRow(query string, args ...interface{}) *sql.Row
	Query(query string, args ...interface{}) (*sql.Rows, error)
}

//WithTx 事务包装（SQLite 单写者：短事务快速提交）
func (m *Meta) WithTx(fn func(tx *sql.Tx) error) error {
	tx, err := m.db.Begin()
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

//Touch 更新最近访问时间（内存缓存；NTFS/relatime 不可靠，自维护）
func (m *Meta) Touch(path string) {
	m.touchMu.Lock()
	m.touches[path] = time.Now().Unix()
	m.touchMu.Unlock()
}

//FlushTouches 批量落盘访问时间（去抖：由模块周期调用与 Close 触发）
func (m *Meta) FlushTouches() {
	m.touchMu.Lock()
	if len(m.touches) == 0 {
		m.touchMu.Unlock()
		return
	}
	pending := m.touches
	m.touches = make(map[string]int64)
	m.touchMu.Unlock()
	_ = m.WithTx(func(tx *sql.Tx) error {
		for p, at := range pending {
			if _, err := tx.Exec(`UPDATE files SET atime=? WHERE path=?`, at, p); err != nil {
				return err
			}
		}
		return nil
	})
}

//Now 当前 unix 秒（集中取时便于测试）
func Now() int64 { return time.Now().Unix() }
