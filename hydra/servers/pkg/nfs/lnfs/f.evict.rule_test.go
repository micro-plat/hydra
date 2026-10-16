package lnfs

import (
	"testing"
	"time"
)

func TestShouldArchive(t *testing.T) {
	now := time.Date(2026, 10, 16, 12, 0, 0, 0, time.Local)
	//3天前访问 → 未超30天不归档
	fp := &eFileFP{ATime: now.AddDate(0, 0, -3)}
	if shouldArchive(now, fp, 720*time.Hour) {
		t.Error("未超过T1不应归档")
	}
	//31天前访问 → 归档
	fp = &eFileFP{ATime: now.AddDate(0, 0, -31)}
	if !shouldArchive(now, fp, 720*time.Hour) {
		t.Error("超过T1应归档")
	}
	//ATime零值时以ModTime兜底（旧.fp兼容）
	fp = &eFileFP{ModTime: now.AddDate(0, 0, -40)}
	if !shouldArchive(now, fp, 720*time.Hour) {
		t.Error("ATime零值应以ModTime兜底")
	}
	//已归档的不再重复归档
	fp = &eFileFP{Status: FileStatusArchived, ATime: now.AddDate(0, 0, -31)}
	if shouldArchive(now, fp, 720*time.Hour) {
		t.Error("已归档不应重复归档")
	}
}

func TestShouldDelete(t *testing.T) {
	now := time.Date(2026, 10, 16, 12, 0, 0, 0, time.Local)
	//归档80天 → 未超90天不删
	fp := &eFileFP{Status: FileStatusArchived, AArchTime: now.AddDate(0, 0, -80)}
	if shouldDelete(now, fp, 2160*time.Hour) {
		t.Error("未超过T2不应删除")
	}
	//归档100天 → 可删
	fp = &eFileFP{Status: FileStatusArchived, AArchTime: now.AddDate(0, 0, -100)}
	if !shouldDelete(now, fp, 2160*time.Hour) {
		t.Error("超过T2应成为删除候选")
	}
	//未归档不删
	fp = &eFileFP{ATime: now.AddDate(0, 0, -400)}
	if shouldDelete(now, fp, 2160*time.Hour) {
		t.Error("未归档不应删除")
	}
}
