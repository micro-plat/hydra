package nfs

import "testing"

func TestEvictAndHistoryOptions(t *testing.T) {
	c := New("/data/nfs",
		WithEvict(720, 2160, 600, 85, 70),
		WithEvictVer(300, 600),
		WithReplace("/nfs/replace"),
		WithHistory("/nfs/history/list", "/nfs/history/get"),
		WithHistoryExts("txt", "docx", "pdf"),
		WithHistoryCount(8),
	)
	//旧 DeleteAfter 语义已映射为 T2s"进回收站"（RecycleAfter）；WithEvictVer 联动启用淘汰总闸
	if !c.EnableEvict || c.ArchiveAfter != 720 || c.RecycleAfter != 2160 || c.DeleteAfter != 0 ||
		c.ArchiveAfterVer != 300 || c.RecycleAfterVer != 600 ||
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
