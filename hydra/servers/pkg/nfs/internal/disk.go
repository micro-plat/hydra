package internal

//DiskUsage 返回path所在磁盘已用百分比(0-100)
func DiskUsage(path string) (int, error) {
	total, free, err := diskSpace(path)
	if err != nil {
		return 0, err
	}
	if total == 0 {
		return 0, nil
	}
	return int((total - free) * 100 / total), nil
}
