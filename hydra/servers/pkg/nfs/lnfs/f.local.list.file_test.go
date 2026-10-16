package lnfs

import "testing"

//目录过滤模式（dir!=""且all=false）下FPS斜杠键须与path+name拼接结果可比对：
//Windows上filepath.Join产出反斜杠，不ToSlash则永不匹配、列表恒为空（回归用例）
//同时验证列表透传文件状态（Status）：归档文件须与active可区分
func TestGetFileListDirFilterAndStatus(t *testing.T) {
	l := newTestLocal(t)
	l.Update("10.0.0.1:8080")
	if _, err := l.SaveFile("docs/a.txt", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	//check重建FPS条目以填充Name（SaveFile仅写Path，目录过滤比较依赖Name）
	if err := l.check(); err != nil {
		t.Fatal(err)
	}
	if err := l.Archive("docs/a.txt"); err != nil {
		t.Fatalf("归档失败: %v", err)
	}

	//目录过滤：仅返回docs目录下的条目
	list := l.getFileList("docs", "", false)
	if len(list) != 1 {
		t.Fatalf("目录过滤模式应返回1条,实际%d条", len(list))
	}
	if list[0].Status != FileStatusArchived {
		t.Fatalf("列表应透传归档状态,实际%q", list[0].Status)
	}

	//全量模式不受影响
	if list := l.getFileList("", "", true); len(list) != 1 {
		t.Fatalf("全量模式应返回1条,实际%d条", len(list))
	}
}
