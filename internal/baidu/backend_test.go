package baidu

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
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

func TestBackend_UploadEmptyFile(t *testing.T) {
	var forms []url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		forms = append(forms, r.Form)
		if r.URL.Query().Get("method") == "precreate" {
			w.Write([]byte(`{"errno":0,"uploadid":"u1","block_list":[],"return_type":1}`))
			return
		}
		w.Write([]byte(`{"errno":0,"fs_id":1,"path":"/x"}`))
	}))
	t.Cleanup(srv.Close)
	client := api.NewClient(api.WithBaseURL(srv.URL), api.WithAccessToken("t"))
	b := NewBackend(&Session{Scene: scene.New(client)})
	local := filepath.Join(t.TempDir(), "empty.txt")
	if err := os.WriteFile(local, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := b.Upload(t.Context(), local, "/apps/cdsync/empty.txt"); err != nil {
		t.Fatal(err)
	}
	if len(forms) != 2 {
		t.Fatalf("请求 %d 次，want 2（Precreate + CreateFile）: %v", len(forms), forms)
	}
	if forms[0].Get("method") != "precreate" || forms[1].Get("method") != "create" {
		t.Fatalf("请求方法: %s, %s", forms[0].Get("method"), forms[1].Get("method"))
	}
	const emptyMD5 = "d41d8cd98f00b204e9800998ecf8427e"
	for _, form := range forms {
		if got := form.Get("block_list"); got != `["`+emptyMD5+`"]` {
			t.Errorf("block_list = %s, want [%s]", got, emptyMD5)
		}
		if form.Get("size") != "0" {
			t.Errorf("size = %s, want 0", form.Get("size"))
		}
		if form.Get("rtype") != "3" {
			t.Errorf("rtype = %s, want 3", form.Get("rtype"))
		}
		if form.Get("local_mtime") == "" {
			t.Error("local_mtime = 空")
		}
		if form.Get("path") != "/apps/cdsync/empty.txt" {
			t.Errorf("path = %s", form.Get("path"))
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

func TestBackend_ListReturnsFilesAndRemembersDirectories(t *testing.T) {
	entries := []*api.ListFileInfo{}
	for i := range listPageSize + 2 {
		entries = append(entries, &api.ListFileInfo{ServerFilename: fmt.Sprintf("f%d", i), Size: 5, LocalMtime: 1700000000})
	}
	entries = append(entries, &api.ListFileInfo{ServerFilename: "sub", Isdir: 1, LocalMtime: 1})
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		r.ParseForm()
		calls = append(calls, q.Get("dir")+r.Form.Get("path")+" start="+q.Get("start")+" limit="+q.Get("limit"))
		switch {
		case q.Get("method") == "create":
			w.Write([]byte(`{"errno":0,"fs_id":3}`))
		case q.Get("dir") == "/apps/cdsync/docs":
			// 第二页只有 2 条，所以只请求了前 listPageSize + 2 条。
			start, _ := strconv.Atoi(q.Get("start"))
			end := min(start+listPageSize, len(entries))
			json.NewEncoder(w).Encode(map[string]any{"errno": 0, "list": entries[start:end]})
		case q.Get("dir") == "/apps/cdsync/empty-but-existing":
			json.NewEncoder(w).Encode(map[string]any{"errno": 0, "list": []any{}})
		default:
			w.Write([]byte(`{"errno":-9,"errmsg":"path not found"}`))
		}
	}))
	t.Cleanup(srv.Close)
	client := api.NewClient(api.WithBaseURL(srv.URL), api.WithAccessToken("t"))
	b := NewBackend(&Session{Scene: scene.New(client)})
	ctx := t.Context()

	got, subdirs, err := b.List(ctx, "/apps/cdsync/docs")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != listPageSize+2 {
		t.Errorf("列出 %d 个文件，want %d", len(got), listPageSize+2)
	}
	if f := got["f1"]; f != (backend.File{Size: 5, ModTime: 1700000000}) {
		t.Errorf("f1 = %+v", f)
	}
	if _, ok := got["sub"]; ok {
		t.Error("子目录不应该算作文件")
	}
	// 子目录和文件来自同一次请求，翻页时也不例外。
	if len(subdirs) != 1 || !subdirs["sub"] {
		t.Errorf("子目录 = %v, want [sub]", subdirs)
	}
	if strings.Join(calls, ";") != "/apps/cdsync/docs start=0 limit=1000;/apps/cdsync/docs start=1000 limit=1000" {
		t.Errorf("分页请求:\n%s", strings.Join(calls, "\n"))
	}

	for _, dir := range []string{"/apps/cdsync/missing", "/apps/cdsync/empty-but-existing"} {
		files, subdirs, err := b.List(ctx, dir)
		if err != nil || len(files) != 0 || len(subdirs) != 0 {
			t.Errorf("List(%s) = %v, %v, %v", dir, files, subdirs, err)
		}
	}

	// 列举过的目录及其上级都算已存在，MkdirAll 不再探测它们；没列到的下层照常探测并创建。
	calls = nil
	if err := b.MkdirAll(ctx, "/apps/cdsync/docs/deep"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(calls, ";"); got != "/apps/cdsync/docs/deep start=0 limit=1;/apps/cdsync/docs/deep start= limit=" {
		t.Errorf("MkdirAll 的请求:\n%s", got)
	}
}

func TestBackend_ListFailsWhenDirectoryVanishesMidway(t *testing.T) {
	// 第一页正好列满，第二页返回 -9：目录在翻页途中不见了，前面的结果不完整，
	// 不能当成列完了，必须报错。
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("start") != "0" {
			w.Write([]byte(`{"errno":-9,"errmsg":"path not found"}`))
			return
		}
		entries := make([]map[string]any, listPageSize)
		for i := range entries {
			entries[i] = map[string]any{"server_filename": fmt.Sprintf("f%d", i), "size": 1, "local_mtime": 1700000000, "isdir": 0}
		}
		json.NewEncoder(w).Encode(map[string]any{"errno": 0, "list": entries})
	}))
	t.Cleanup(srv.Close)
	client := api.NewClient(api.WithBaseURL(srv.URL), api.WithAccessToken("t"))
	b := NewBackend(&Session{Scene: scene.New(client)})

	if _, _, err := b.List(t.Context(), "/apps/cdsync/docs"); err == nil {
		t.Fatal("翻页途中目录消失应该返回错误")
	}
}

func TestBackend_ListClassifiesErrors(t *testing.T) {
	// 与其他用例并行：SDK 对每个失败请求都会退避重试 3 次。
	t.Parallel()
	b, _ := drive(t, func(method, _ string) int {
		if method == "list" {
			return 31034
		}
		return 0
	})
	_, _, err := b.List(t.Context(), "/apps/cdsync")
	if err == nil || backend.KindOf(err) != backend.KindRateLimited {
		t.Errorf("List 被限流时应返回 KindRateLimited，得到 %v", err)
	}
}
