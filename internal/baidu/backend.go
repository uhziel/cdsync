package baidu

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"os"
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

// MkdirAll 逐级创建 remoteDir。remoteDir 必须在 AppDir 之下，由调用方保证：
// bd: 目标经 ParseRemote 规范化，只能是应用目录下的子路径。
func (b *Backend) MkdirAll(ctx context.Context, remoteDir string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	dir := AppDir
	for seg := range strings.SplitSeq(strings.TrimPrefix(remoteDir, AppDir), "/") {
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

// listPageSize 是列举目录时每页请求的条数，也是开放平台建议的上限。
const listPageSize = 1000

// List 列出 dir 下一层的文件和子目录。dir 不存在时返回空的结果，不算错误。
// 列举成功的目录同时被记为已存在，之后的 MkdirAll 不再探测它。
func (b *Backend) List(ctx context.Context, dir string) (map[string]backend.File, map[string]bool, error) {
	files := map[string]backend.File{}
	subdirs := map[string]bool{}
	for start := 0; ; start += listPageSize {
		entries, err := b.listPage(ctx, dir, start)
		if err != nil {
			// 只有第一页的 -9 才说明目录不存在；翻页途中目录不见了，
			// 前面几页的结果不完整，不能当成列完了。
			if start == 0 && api.IsErrno(err, api.ErrnoPathNotExist) {
				return files, subdirs, nil
			}
			return nil, nil, classify(err)
		}
		for _, e := range entries {
			if e.Isdir == 0 {
				files[e.ServerFilename] = backend.File{Size: e.Size, ModTime: e.LocalMtime}
			} else {
				subdirs[e.ServerFilename] = true
			}
		}
		if len(entries) < listPageSize {
			break
		}
	}
	b.mu.Lock()
	// 目录存在，它在应用目录下的各级上级目录自然也存在。
	d := AppDir
	b.dirs[d] = true
	for seg := range strings.SplitSeq(strings.TrimPrefix(dir, AppDir), "/") {
		if seg == "" {
			continue
		}
		d += "/" + seg
		b.dirs[d] = true
	}
	b.mu.Unlock()
	return files, subdirs, nil
}

func (b *Backend) listPage(ctx context.Context, dir string, start int) ([]*api.ListFileInfo, error) {
	resp, err := b.scene.Client().File.List(ctx, &api.ListParams{Dir: dir, Start: new(start), Limit: new(listPageSize)})
	if err != nil {
		return nil, err
	}
	return resp.List, nil
}

func (b *Backend) Upload(ctx context.Context, localPath, remotePath string) error {
	info, err := os.Stat(localPath)
	if err != nil {
		return err
	}
	if info.Size() == 0 {
		return b.uploadEmpty(ctx, remotePath, info.ModTime().Unix())
	}
	// rtype=3 表示覆盖同名文件。SDK 注释对 rtype 的说明与开放平台文档不一致，以文档为准。
	rtype := 3
	_, err = b.scene.UploadFile(ctx, &scene.UploadFileParams{
		LocalPath:  localPath,
		RemotePath: remotePath,
		RType:      &rtype,
	})
	if err != nil {
		return classify(err)
	}
	return nil
}

// uploadEmpty 上传 0 字节文件。SDK 的 UploadFile 走不通：空文件算不出分片，
// 而 Precreate 要求 block_list 至少有一项。百度约定 0 字节文件用空内容的 MD5
// 作为唯一分片，服务端会直接秒传。
func (b *Backend) uploadEmpty(ctx context.Context, remotePath string, mtime int64) error {
	empty := md5.Sum(nil)
	blockList := []string{hex.EncodeToString(empty[:])}
	client := b.scene.Client()
	resp, err := client.Upload.Precreate(ctx, &api.PrecreateParams{
		Path:       remotePath,
		Size:       0,
		LocalMtime: &mtime,
		BlockList:  blockList,
		RType:      new(3),
	})
	if err != nil {
		return classify(err)
	}
	if resp.ReturnType == 2 {
		return nil
	}
	_, err = client.Upload.CreateFile(ctx, &api.CreateFileParams{
		Path:       remotePath,
		Size:       0,
		LocalMtime: &mtime,
		UploadID:   resp.UploadID,
		BlockList:  blockList,
		RType:      new(3),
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
