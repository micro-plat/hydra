package internal

import (
	"os"
	"runtime"
	"testing"
)

func TestDiskUsage(t *testing.T) {
	p, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	used, err := DiskUsage(p)
	if err != nil {
		t.Fatalf("查询磁盘使用率失败: %v", err)
	}
	if used < 0 || used > 100 {
		t.Fatalf("使用率超出范围: %d", used)
	}
	t.Logf("磁盘使用率: %d%%", used)
}

//TestDiskUsageErrorPathNotExist 不存在的路径：必须返回0和错误，不能panic
func TestDiskUsageErrorPathNotExist(t *testing.T) {
	var badPath string
	if runtime.GOOS == "windows" {
		badPath = `Z:\nonexistent-nfs-disk-test`
	} else {
		badPath = "/nonexistent/nfs/disk/test"
	}
	used, err := DiskUsage(badPath)
	if err == nil {
		t.Fatalf("路径%s应查询失败", badPath)
	}
	if used != 0 {
		t.Fatalf("出错时使用率应为0,实际:%d", used)
	}
	t.Logf("预期错误: %v", err)
}

//TestDiskUsageErrorPathNUL 含NUL的非法路径：两平台均必然失败（Windows侧UTF16PtrFromString直接报错），
//验证错误包装不触发panic
func TestDiskUsageErrorPathNUL(t *testing.T) {
	used, err := DiskUsage("bad\x00path")
	if err == nil {
		t.Fatal("含NUL路径应查询失败")
	}
	if used != 0 {
		t.Fatalf("出错时使用率应为0,实际:%d", used)
	}
}
