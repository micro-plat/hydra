//go:build !windows

package internal

import "golang.org/x/sys/unix"

func diskSpace(path string) (total uint64, free uint64, err error) {
	var st unix.Statfs_t
	if err = unix.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	return uint64(st.Bsize) * st.Blocks, uint64(st.Bsize) * st.Bavail, nil
}
