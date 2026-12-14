package meta

//schemaDDL 五表 DDL（设计 §7.2；CREATE IF NOT EXISTS 幂等，自动建表/演进）
var schemaDDL = []string{

	//文件主表：全模式统一，一行一物理文件
	`CREATE TABLE IF NOT EXISTS files (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  path        TEXT NOT NULL UNIQUE,
  mode        INTEGER NOT NULL DEFAULT 0,
  ref_id      TEXT,
  ver_id      TEXT,
  file_id     TEXT UNIQUE,
  orig_name   TEXT,
  ext         TEXT,
  size        INTEGER NOT NULL DEFAULT 0,
  md5         TEXT,
  status      INTEGER NOT NULL DEFAULT 0,
  atime       INTEGER NOT NULL,
  stage_time  INTEGER NOT NULL DEFAULT 0,
  content_ver INTEGER NOT NULL DEFAULT 0,
  hosts       TEXT,
  UNIQUE(ref_id, ver_id)
)`,
	`CREATE INDEX IF NOT EXISTS idx_files_sweeper ON files(mode, status, atime)`,
	`CREATE INDEX IF NOT EXISTS idx_files_ref     ON files(ref_id)`,

	//墓碑：删除防复活
	`CREATE TABLE IF NOT EXISTS tombstones (
  path        TEXT PRIMARY KEY,
  mode        INTEGER NOT NULL,
  file_id     TEXT,
  tomb_time   INTEGER NOT NULL,
  content_ver INTEGER NOT NULL,
  purge_after INTEGER NOT NULL
)`,

	//全变更事件流水（F13）
	`CREATE TABLE IF NOT EXISTS events (
  id     INTEGER PRIMARY KEY AUTOINCREMENT,
  path   TEXT NOT NULL,
  kind   TEXT NOT NULL,
  actor  TEXT,
  detail TEXT,
  at     INTEGER NOT NULL
)`,
	`CREATE INDEX IF NOT EXISTS idx_events_path ON events(path, id)`,

	//增量同步水位
	`CREATE TABLE IF NOT EXISTS sync_log (
  id   INTEGER PRIMARY KEY AUTOINCREMENT,
  path TEXT NOT NULL,
  kind TEXT NOT NULL
)`,

	//对端拉取水位（墓碑确认制 GC 依据，D18）
	`CREATE TABLE IF NOT EXISTS peers (
  name     TEXT PRIMARY KEY,
  last_ack INTEGER NOT NULL,
  updated  INTEGER NOT NULL
)`,

	//节点自身属性（k-v）：node_name 为跨重启稳定的同步身份——
	//hostname+pid 默认身份每次重启都是新对端，死名低水位会压制 MinPeerAck/墓碑GC/流水裁剪
	`CREATE TABLE IF NOT EXISTS node_meta (
  k TEXT PRIMARY KEY,
  v TEXT NOT NULL
)`,
}
