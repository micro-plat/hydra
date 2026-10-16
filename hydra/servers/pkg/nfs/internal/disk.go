package internal

import "fmt"

//DiskUsage 返回path所在磁盘已用百分比(0-100)
//平台语义：Windows取GetDiskFreeSpaceEx的"当前用户可用"，Unix取Statfs的Bavail（非root可用），
//两者均为近似值（保留块/配额会导致偏差），水位线决策容忍此偏差
func DiskUsage(path string) (int, error) {
	total, free, err := diskSpace(path)
	if err != nil {
		return 0, fmt.Errorf("查询磁盘使用率失败(%s): %w", path, err)
	}
	if total == 0 {
		return 0, nil
	}
	//个别文件系统对保留块的统计异常时可能报出free>total，钳制以保证使用率恒在0-100内
	if free > total {
		free = total
	}
	return int((total - free) * 100 / total), nil
}
