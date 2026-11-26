package cli

import (
	"fmt"
	"path"
	"sort"
	"strings"
	"testing"
)

// e2eSrc 与 copy 命令使用同样的方式解析源目录（解析符号链接后的绝对路径）。
func e2eSrc(t *testing.T, src string) string {
	t.Helper()
	resolved, err := resolveSource(src)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

// listing 返回 dir 下一层的条目：应用目录固定存在，其余目录与文件来自已上传的路径。
// dir 不存在时返回 errno -9，与开放平台一致。
func (f *fakeBaidu) listing(dir string) string {
	const entry = `{"fs_id":2,"path":%q,"server_filename":%q,"size":5,"local_mtime":1700000000,"isdir":%d}`
	seen := map[string]bool{}
	var entries []string
	for p := range f.uploaded {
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
			entries = append(entries, fmt.Sprintf(entry, dir+"/"+name, name, isDir))
		}
	}
	if len(entries) == 0 && dir != "/apps/cdsync" {
		return `{"errno":-9,"errmsg":"path not found"}`
	}
	sort.Strings(entries)
	return fmt.Sprintf(`{"errno":0,"list":[%s]}`, strings.Join(entries, ","))
}
