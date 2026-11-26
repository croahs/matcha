//go:build !windows

package graph

import (
	"os"
	"syscall"
)

// lockAcrossProcesses takes an exclusive lock beside path, which the TUI and
// the daemon both write.
func lockAcrossProcesses(path string) (unlock func(), err error) {
	f, err := os.OpenFile(path+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close() //nolint:errcheck,gosec
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close() //nolint:errcheck,gosec
	}, nil
}
