package baidu

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/baidu-netdisk/baidu-drive-sdk-go/baidudriver/api"
	"github.com/baidu-netdisk/baidu-drive-sdk-go/baidudriver/scene"

	"cdsync/internal/backend"
)

// drive 起一个假的网盘，返回记录请求的处理器。
func drive(t *testing.T, errnoFor func(method, path string) int) (*Backend, *[]string) {
	t.Helper()
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		method := r.URL.Query().Get("method")
		path := r.Form.Get("path")
		if path == "" {
			path = r.URL.Query().Get("path")
		}
		calls = append(calls, method+" "+path+" rtype="+r.Form.Get("rtype")+" isdir="+r.Form.Get("isdir")+" uploadid="+r.URL.Query().Get("uploadid"))
		if code := errnoFor(method, r.Form.Get("path")); code != 0 {
			fmt.Fprintf(w, "{\"errno\":%d,\"errmsg\":\"fake\"}", code)
			return
		}
		switch method {
		case "precreate":
			w.Write([]byte(`{"errno":0,"uploadid":"u1","block_list":[0],"return_type":1}`))
		case "upload":
			w.Write([]byte(`{"errno":0,"md5":"slice-md5"}`))
		default:
			w.Write([]byte(`{"errno":0,"fs_id":1,"path":"/x"}`))
		}
	}))
	t.Cleanup(srv.Close)
	client := api.NewClient(api.WithBaseURL(srv.URL), api.WithPCSBaseURL(srv.URL), api.WithAccessToken("t"))
	b := NewBackend(&Session{Scene: scene.New(client)})
	return b, &calls
}

func TestBackend_UploadOverwritesWithRtype3(t *testing.T) {
	b, calls := drive(t, func(string, string) int { return 0 })
	local := filepath.Join(t.TempDir(), "a.txt")
	os.WriteFile(local, []byte("hello"), 0o600)

	if err := b.Upload(context.Background(), local, "/apps/cdsync/sub/a.txt"); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(*calls, "\n")
	// 预上传与创建文件都必须带 rtype=3（覆盖），分片上传指向同一个远端路径。
	for _, want := range []string{"precreate /apps/cdsync/sub/a.txt rtype=3", "upload /apps/cdsync/sub/a.txt rtype= isdir= uploadid=u1", "create /apps/cdsync/sub/a.txt rtype=3"} {
		if !strings.Contains(got, want) {
			t.Errorf("上传请求里缺少 %q:\n%s", want, got)
		}
	}
}

func TestBackend_ClassifiesErrors(t *testing.T) {
	for _, c := range []struct {
		errno int
		kind  backend.Kind
	}{
		{31365, backend.KindOverSize},
		{31364, backend.KindOverSize},
		{20012, backend.KindRateLimited},
		{31034, backend.KindRateLimited},
		{-10, backend.KindOther},
	} {
		// 并行跑：SDK 对每个失败请求都会退避重试 3 次。
		t.Run(fmt.Sprint(c.errno), func(t *testing.T) {
			t.Parallel()
			b, _ := drive(t, func(method, _ string) int {
				if method == "precreate" {
					return c.errno
				}
				return 0
			})
			local := filepath.Join(t.TempDir(), "a.txt")
			os.WriteFile(local, []byte("hello"), 0o600)
			err := b.Upload(context.Background(), local, "/apps/cdsync/a.txt")
			if err == nil {
				t.Fatalf("errno %d: 应该返回错误", c.errno)
			}
			if got := backend.KindOf(err); got != c.kind {
				t.Errorf("errno %d 被归类为 %v, want %v", c.errno, got, c.kind)
			}
			if c.kind == backend.KindOverSize && !strings.Contains(err.Error(), "单文件上限") {
				t.Errorf("errno %d: 错误信息应该说明是超过单文件上限，得到 %v", c.errno, err)
			}
		})
	}
}

func TestBackend_MkdirAllCreatesOnlyMissingDirectories(t *testing.T) {
	existing := map[string]bool{}
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		method := r.URL.Query().Get("method")
		p := r.Form.Get("path")
		if p == "" {
			p = r.URL.Query().Get("dir")
		}
		calls = append(calls, method+" "+p)
		reply := func(v map[string]any) { json.NewEncoder(w).Encode(v) }
		switch method {
		case "list":
			if existing[p] {
				reply(map[string]any{"errno": 0, "list": []any{}})
			} else {
				reply(map[string]any{"errno": -9, "errmsg": "path not found"})
			}
		case "create":
			if existing[p] {
				reply(map[string]any{"errno": -8})
			} else {
				existing[p] = true
				reply(map[string]any{"errno": 0, "fs_id": 3})
			}
		default:
			reply(map[string]any{"errno": 0})
		}
	}))
	t.Cleanup(srv.Close)
	client := api.NewClient(api.WithBaseURL(srv.URL), api.WithAccessToken("t"))

	dir := "/apps/cdsync/test/docs"
	b := NewBackend(&Session{Scene: scene.New(client)})
	if err := b.MkdirAll(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	// 第一层不存在：列出来得到 -9，于是创建；第二层同理。
	if got := strings.Join(calls, ";"); got != "list /apps/cdsync/test;create /apps/cdsync/test;list /apps/cdsync/test/docs;create /apps/cdsync/test/docs" {
		t.Fatalf("第一次的请求:\n%s", got)
	}

	calls = nil
	b = NewBackend(&Session{Scene: scene.New(client)})
	if err := b.MkdirAll(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	// 目录都已存在：只列，不创建。
	if got := strings.Join(calls, ";"); got != "list /apps/cdsync/test;list /apps/cdsync/test/docs" {
		t.Fatalf("目录已存在时的请求:\n%s", got)
	}

	calls = nil
	if err := b.MkdirAll(context.Background(), dir+"/sub"); err != nil {
		t.Fatal(err)
	}
	// 本次运行里已确认过的层不再请求。
	if got := strings.Join(calls, ";"); got != "list /apps/cdsync/test/docs/sub;create /apps/cdsync/test/docs/sub" {
		t.Fatalf("加深一层后的请求:\n%s", got)
	}
}
