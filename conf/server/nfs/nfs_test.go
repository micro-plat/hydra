package nfs

import "testing"

func TestEvictAndHistoryOptions(t *testing.T) {
	c := New("/data/nfs",
		WithEvict(720, 2160, 600, 85, 70),
		WithReplace("/nfs/replace"),
		WithHistory("/nfs/history/list", "/nfs/history/get"),
		WithHistoryExts("txt", "docx", "pdf"),
		WithHistoryCount(8),
	)
	if !c.EnableEvict || c.ArchiveAfter != 720 || c.DeleteAfter != 2160 ||
		c.EvictInterval != 600 || c.DiskHighWatermark != 85 || c.DiskLowWatermark != 70 {
		t.Fatalf("evict配置错误: %+v", c)
	}
	if !c.AllowReplace || c.ReplaceService != "/nfs/replace" {
		t.Fatalf("replace配置错误: %+v", c)
	}
	if !c.AllowHistory || c.HistoryListService != "/nfs/history/list" ||
		c.HistoryDownloadService != "/nfs/history/get" || c.HistoryCount != 8 ||
		len(c.HistoryExts) != 3 || c.HistoryExts[0] != "txt" {
		t.Fatalf("history配置错误: %+v", c)
	}
}
