package internal

import (
	"os"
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
