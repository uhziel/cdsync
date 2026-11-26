//go:build windows

package manifest

import (
	"errors"
	"os"
	"syscall"
	"unsafe"
)

// 标准库的 syscall 没有 LockFileEx，直接调用 kernel32。
var (
	lockFileEx          = syscall.NewLazyDLL("kernel32.dll").NewProc("LockFileEx")
	errWinLockViolation = errors.New("锁已被占用")
)

const (
	lockfileExclusiveLock   = 0x2
	lockfileFailImmediately = 0x1
	winErrorLockViolation   = 0x21 // ERROR_LOCK_VIOLATION
)

func tryLock(f *os.File) error {
	ol := new(syscall.Overlapped)
	ok, _, _ := lockFileEx.Call(uintptr(f.Fd()), lockfileExclusiveLock|lockfileFailImmediately, 0, 1, 0, uintptr(unsafe.Pointer(ol)))
	if ok != 0 {
		return nil
	}
	err := syscall.GetLastError()
	if err == syscall.Errno(winErrorLockViolation) {
		return errWinLockViolation
	}
	return err
}

func isLocked(err error) bool { return errors.Is(err, errWinLockViolation) }

// isStale 在 Windows 上不做判断：句柄不共享删除，文件在放锁之前不会消失。
func isStale(*os.File, string) (bool, error) { return false, nil }

// releaseLock 先关句柄再删文件，否则删除会因文件被占用而失败。
func releaseLock(f *os.File, path string) {
	f.Close()
	os.Remove(path)
}
