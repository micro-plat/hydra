package store

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

//Local 本地目录后端：逻辑路径直接映射为 <root>/ 下相对路径
type Local struct {
	root string
}

//NewLocal 构建本地目录后端（root 为绝对或相对的工作根目录）
func NewLocal(root string) (*Local, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("解析本地NFS根目录失败(%s):%w", root, err)
	}
	if err := os.MkdirAll(abs, 0755); err != nil {
		return nil, fmt.Errorf("创建本地NFS根目录失败(%s):%w", abs, err)
	}
	return &Local{root: abs}, nil
}

//Root 工作根目录（服务侧 tmp 缓存、.history 等本地附属设施挂载点）
func (l *Local) Root() string { return l.root }

//resolve 逻辑路径 → 物理绝对路径（防穿越：Clean 后必须仍以 root 内为界）
func (l *Local) resolve(p string) string {
	clean := path.Clean("/" + strings.TrimPrefix(p, "/"))
	return filepath.Join(l.root, filepath.FromSlash(clean))
}

func (l *Local) Put(p string, r io.Reader, size int64) error {
	dst := l.resolve(p)
	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return fmt.Errorf("创建目录失败(%s):%w", filepath.Dir(dst), err)
	}
	//原子落盘：临时文件+rename顶替（进程被杀至多留下.tmp残骸，不留半写文件）
	tmp := dst + ".nfs.tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0644)
	if err != nil {
		return fmt.Errorf("创建临时文件失败(%s):%w", tmp, err)
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		os.Remove(tmp)
		return fmt.Errorf("写入文件失败(%s):%w", tmp, err)
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("关闭临时文件失败(%s):%w", tmp, err)
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("落盘失败(%s):%w", dst, err)
	}
	return nil
}

func (l *Local) Get(p string) (io.ReadCloser, error) {
	f, err := os.Open(l.resolve(p))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fs.ErrNotExist
		}
		return nil, err
	}
	return f, nil
}

func (l *Local) Move(from, to string) error {
	src := l.resolve(from)
	dst := l.resolve(to)
	//幂等：源失+目标在＝本次移动已完成（Move 先行、后续事务失败重试时源已不在，
	//按失败处理会把行卡死在旧状态直到重启对账）
	if _, serr := os.Stat(src); serr != nil {
		if _, derr := os.Stat(dst); derr == nil {
			return nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return fmt.Errorf("创建目标目录失败(%s):%w", filepath.Dir(dst), err)
	}
	if err := os.Rename(src, dst); err != nil {
		//跨盘 rename 失败时回退为 copy+delete（Move 语义必须达成）
		if copyErr := copyFile(src, dst); copyErr != nil {
			return fmt.Errorf("移动文件失败(%s→%s):%w/%w", src, dst, err, copyErr)
		}
		if err := os.Remove(src); err != nil {
			return fmt.Errorf("移动后删除源文件失败(%s):%w", src, err)
		}
	}
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}

func (l *Local) Delete(p string) error {
	if err := os.Remove(l.resolve(p)); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("删除文件失败(%s):%w", p, err)
	}
	return nil
}

func (l *Local) List(prefix string) ([]ObjectInfo, error) {
	base := l.resolve(prefix)
	list := make([]ObjectInfo, 0, 64)
	err := filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			//前缀本身不存在：空结果而非错误（对账语义：无对象=无条目）
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(l.root, p)
		if rerr != nil {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		list = append(list, ObjectInfo{
			Path:  path.Clean(filepath.ToSlash(rel)),
			Size:  info.Size(),
			Mtime: info.ModTime().Unix(),
		})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("枚举目录失败(%s):%w", prefix, err)
	}
	return list, nil
}

func (l *Local) Stat(p string) (*ObjectInfo, bool, error) {
	info, err := os.Stat(l.resolve(p))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if info.IsDir() {
		return nil, false, nil
	}
	return &ObjectInfo{Path: p, Size: info.Size(), Mtime: info.ModTime().Unix()}, true, nil
}

func (l *Local) Local() bool  { return true }
func (l *Local) Close() error { return nil }

//LocalRoot 本地层根目录（本地后端恒有）
func (l *Local) LocalRoot() (string, bool) { return l.root, true }
