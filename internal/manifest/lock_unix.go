//go:build !windows

package manifest

import (
	"errors"
	"os"
	"syscall"
)

func tryLock(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

func isLocked(err error) bool {
	return errors.Is(err, syscall.EWOULDBLOCK)
}

// isStale 报告 f 是否已经不是 path 所指的文件。
func isStale(f *os.File, path string) (bool, error) {
	fi, err := f.Stat()
	if err != nil {
		return false, err
	}
	pi, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return !os.SameFile(fi, pi), nil
}

// releaseLock 先删文件再放锁：后来者要么被拒绝，要么在 isStale 里发现拿错了文件。
func releaseLock(f *os.File, path string) {
	os.Remove(path)
	f.Close()
}
