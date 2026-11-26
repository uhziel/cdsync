package baidu

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/baidu-netdisk/baidu-drive-sdk-go/baidudriver/api"
	"github.com/baidu-netdisk/baidu-drive-sdk-go/baidudriver/scene"

	"cdsync/internal/backend"
)

// 开放平台的错误码。
const (
	errnoOverSliceLimit = 31364 // 分片数超过上限
	errnoOverSizeLimit  = 31365 // 文件总大小超过上限
	errnoFrequency      = 20012 // 请求频率超限
	errnoLimitExceeded  = 31034 // 触发限流
)

// Backend 通过 SDK 访问百度网盘，实现 backend.Backend。
type Backend struct {
	scene *scene.Scene

	mu   sync.Mutex
	dirs map[string]bool // 本次运行中已确认存在的目录
}

// NewBackend 创建后端。
func NewBackend(s *Session) *Backend {
	return &Backend{scene: s.Scene, dirs: map[string]bool{}}
}

func (b *Backend) MkdirAll(ctx context.Context, remoteDir string) error {
	if remoteDir != AppDir && !strings.HasPrefix(remoteDir, AppDir+"/") {
		return fmt.Errorf("目录 %s 不在应用目录 %s 之下", remoteDir, AppDir)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	dir := AppDir
	for _, seg := range strings.Split(strings.TrimPrefix(remoteDir, AppDir), "/") {
		if seg == "" {
			continue
		}
		dir += "/" + seg
		if b.dirs[dir] {
			continue
		}
		if err := b.ensureDir(ctx, dir); err != nil {
			return err
		}
		b.dirs[dir] = true
	}
	return nil
}

// ensureDir 确认目录存在，只在它确实不存在时才创建。
// 先列一次它的内容：开放平台对不存在的目录返回 -9。已存在时不去创建，
// 避免依赖“创建已有目录”时接口的错误码。
func (b *Backend) ensureDir(ctx context.Context, dir string) error {
	one := 1
	_, err := b.scene.Client().File.List(ctx, &api.ListParams{Dir: dir, Limit: &one})
	if err == nil {
		return nil
	}
	if !api.IsErrno(err, api.ErrnoPathNotExist) {
		return classify(err)
	}
	_, err = b.scene.Client().FileManager.Mkdir(ctx, &api.MkdirParams{Path: dir})
	if err != nil && !api.IsErrno(err, api.ErrnoFileAlreadyExist) {
		return classify(err)
	}
	return nil
}

func (b *Backend) Upload(ctx context.Context, localPath, remotePath string) error {
	// rtype=3 表示覆盖同名文件。SDK 注释对 rtype 的说明与开放平台文档不一致，以文档为准。
	rtype := 3
	_, err := b.scene.UploadFile(ctx, &scene.UploadFileParams{
		LocalPath:  localPath,
		RemotePath: remotePath,
		RType:      &rtype,
	})
	if err != nil {
		return classify(err)
	}
	return nil
}

func classify(err error) error {
	var apiErr *api.APIError
	if !errors.As(err, &apiErr) {
		return err
	}
	switch apiErr.Errno {
	case errnoOverSliceLimit, errnoOverSizeLimit:
		return &backend.Error{Kind: backend.KindOverSize, Err: errors.New("超过百度账号的单文件上限")}
	case errnoFrequency, errnoLimitExceeded:
		return &backend.Error{Kind: backend.KindRateLimited, Err: err}
	}
	return err
}
