// Package backend 定义复制引擎对网盘的最小依赖。
package backend

import (
	"context"
	"errors"
)

// Backend 是复制引擎需要的全部网盘操作。
type Backend interface {
	// MkdirAll 创建 remoteDir 及其尚不存在的各级子目录。
	MkdirAll(ctx context.Context, remoteDir string) error
	// Upload 把本地文件上传到 remotePath，覆盖同名文件。
	Upload(ctx context.Context, localPath, remotePath string) error
}

// Kind 是后端错误的分类，决定引擎如何处置失败的文件。
type Kind int

const (
	KindOther       Kind = iota // 普通失败
	KindOverSize                // 超过账号的单文件上限
	KindRateLimited             // 被限流，值得暂停后重试
)

// Error 是带分类的后端错误。
type Error struct {
	Kind Kind
	Err  error
}

func (e *Error) Error() string { return e.Err.Error() }

func (e *Error) Unwrap() error { return e.Err }

// KindOf 返回 err 的分类；不是后端错误时返回 KindOther。
func KindOf(err error) Kind {
	var e *Error
	if errors.As(err, &e) {
		return e.Kind
	}
	return KindOther
}
