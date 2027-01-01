//go:build !linux

package collector

import "errors"

// Only Linux has the mount table this is used with. The stub lets the
// project build on a Mac.
func statfs(string) (mountSpace, error) {
	return mountSpace{}, errors.ErrUnsupported
}
