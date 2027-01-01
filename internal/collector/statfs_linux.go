package collector

import "syscall"

func statfs(path string) (mountSpace, error) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(path, &s); err != nil {
		return mountSpace{}, err
	}
	// The counts are in fragments. ZFS reports a far larger Bsize.
	unit := uint64(s.Frsize)
	return mountSpace{s.Blocks * unit, s.Bfree * unit, s.Bavail * unit}, nil
}
