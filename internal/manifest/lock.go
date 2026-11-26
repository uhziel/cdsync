package manifest

import (
	"errors"
	"os"
	"path/filepath"
)

// ErrLocked 表示另一个进程正持有锁。
var ErrLocked = errors.New("已被其他进程锁定")

// AcquireLock 对 path 加排他锁，返回的函数用来释放锁并删除锁文件。
// 锁随进程结束自动释放，所以崩溃后不会留下“仍在锁定”的状态。
func AcquireLock(path string) (release func(), err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	// 持有者释放时会删除锁文件。我们可能恰好打开了那个即将被删的旧文件并锁住了它，
	// 这时按路径看到的已经是另一个文件，必须重新获取。
	for range 5 {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return nil, err
		}
		if err := tryLock(f); err != nil {
			f.Close()
			if isLocked(err) {
				return nil, ErrLocked
			}
			return nil, err
		}
		stale, err := isStale(f, path)
		if err != nil {
			f.Close()
			return nil, err
		}
		if !stale {
			return func() { releaseLock(f, path) }, nil
		}
		f.Close()
	}
	return nil, errors.New("多次尝试后仍拿不到锁，请重试")
}
