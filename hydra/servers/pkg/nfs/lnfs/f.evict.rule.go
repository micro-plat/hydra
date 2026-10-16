package lnfs

import "time"

//shouldArchive active状态且超过TTL未访问 → 应归档
func shouldArchive(now time.Time, fp *eFileFP, ttl time.Duration) bool {
	if fp.IsArchived() {
		return false
	}
	return now.Sub(fp.GetATime()) > ttl
}

//shouldDelete 已归档且归档后超过TTL未访问 → 删除候选
func shouldDelete(now time.Time, fp *eFileFP, ttl time.Duration) bool {
	if !fp.IsArchived() || fp.AArchTime.IsZero() {
		return false
	}
	return now.Sub(fp.AArchTime) > ttl
}
