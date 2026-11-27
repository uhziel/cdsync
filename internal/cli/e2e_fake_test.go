package cli

import (
	"fmt"
	"path"
	"sort"
	"strings"
)

// remoteFile 是 fakeBaidu 网盘上的一个文件。
type remoteFile struct {
	size  string // 上传时带的 size
	mtime string // 上传时带的 local_mtime，Unix 秒
}

// listing 返回 dir 下一层的条目：应用目录固定存在，其余目录与文件来自已上传的路径。
// 文件带着上传时的 size 和 local_mtime。dir 不存在时返回 errno -9，与开放平台一致。
func (f *fakeBaidu) listing(dir string) string {
	const entry = `{"fs_id":2,"path":%q,"server_filename":%q,"size":%s,"local_mtime":%s,"isdir":%d}`
	seen := map[string]bool{}
	var entries []string
	for p, file := range f.uploaded {
		if !strings.HasPrefix(p, dir+"/") {
			continue
		}
		rest := strings.TrimPrefix(p, dir+"/")
		name, isDir := rest, 0
		if child, ok := strings.CutSuffix(rest, path.Base(rest)); ok && child != "" {
			name, isDir = strings.TrimSuffix(child, "/"), 1
		}
		if !seen[name] {
			seen[name] = true
			entries = append(entries, fmt.Sprintf(entry, dir+"/"+name, name, file.size, file.mtime, isDir))
		}
	}
	if len(entries) == 0 && dir != "/apps/cdsync" {
		return `{"errno":-9,"errmsg":"path not found"}`
	}
	sort.Strings(entries)
	return fmt.Sprintf(`{"errno":0,"list":[%s]}`, strings.Join(entries, ","))
}
