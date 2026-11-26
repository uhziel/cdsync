package cli

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"cdsync/internal/baidu"
	"cdsync/internal/manifest"
)

// fakeBaidu 模拟开放平台的 OAuth 端点和 cdsync 用到的网盘接口。
type fakeBaidu struct {
	mu       sync.Mutex
	polls    int
	uploaded map[string]bool
}

func (f *fakeBaidu) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	q := r.URL.Query()
	r.ParseForm()
	json := func(s string) { w.Write([]byte(s)) }
	switch {
	case r.URL.Path == "/device/code":
		json(`{"device_code":"dc","user_code":"ABCD","verification_url":"https://openapi.baidu.com/device","expires_in":300,"interval":0}`)
	case r.URL.Path == "/token":
		f.polls++
		if f.polls < 2 {
			json(`{"error":"authorization_pending"}`)
			return
		}
		json(`{"access_token":"at","refresh_token":"rt","expires_in":2592000}`)
	case q.Get("method") == "uinfo":
		json(`{"errno":0,"uk":42,"netdisk_name":"nick"}`)
	case q.Get("method") == "quota":
		json(`{"errno":0,"total":1099511627776,"used":1073741824}`)
	case r.URL.Path == "/api/quota":
		json(`{"errno":0,"total":1099511627776,"used":1073741824}`)
	case q.Get("method") == "list":
		json(f.listing(q.Get("dir")))
	case r.URL.Path == "/rest/2.0/xpan/file" && r.Form.Get("isdir") == "1":
		json(`{"errno":0,"fs_id":3,"path":"` + r.Form.Get("path") + `"}`)
	case q.Get("method") == "precreate":
		p := r.Form.Get("path")
		if r.Form.Get("rtype") != "3" {
			json(`{"errno":2,"errmsg":"rtype must be 3"}`)
			return
		}
		if strings.HasSuffix(p, "fail.txt") {
			json(`{"errno":-6,"errmsg":"access denied"}`)
			return
		}
		f.uploaded[p] = true
		json(`{"errno":0,"return_type":2}`) // 秒传成功
	default:
		http.Error(w, "unexpected "+r.URL.String(), http.StatusNotFound)
	}
}

func write(t *testing.T, path, content string, mtime time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

type e2e struct {
	t   *testing.T
	srv *fakeBaidu
	src string
}

func newE2E(t *testing.T, files map[string]string) *e2e {
	t.Helper()
	srv := &fakeBaidu{uploaded: map[string]bool{}}
	server := httptest.NewServer(srv)
	t.Cleanup(server.Close)
	t.Cleanup(baidu.SetTestEndpoints(server.URL, server.URL))

	t.Setenv("BAIDU_APP_KEY", "ak")
	t.Setenv("BAIDU_SECRET_KEY", "sk")
	t.Setenv("CDSYNC_CONFIG_DIR", filepath.Join(t.TempDir(), "cfg"))
	src := t.TempDir()
	for name, content := range files {
		write(t, filepath.Join(src, name), content, time.Unix(1_700_000_000, 0))
	}
	return &e2e{t: t, srv: srv, src: src}
}

// run 执行一条命令，返回退出码和 stdout + stderr。
func (e *e2e) run(ctx context.Context, args ...string) (int, string) {
	e.t.Helper()
	var out, errOut strings.Builder
	code := Main(ctx, args, &out, &errOut)
	return code, out.String() + errOut.String()
}

func (e *e2e) copy(args ...string) (int, string) {
	e.t.Helper()
	return e.run(context.Background(), append([]string{"copy", e.src, "bd:"}, args...)...)
}

func (e *e2e) assert(code int, out string, wantCode int, wants ...string) {
	e.t.Helper()
	if code != wantCode {
		e.t.Errorf("退出码 %d, want %d; 输出:\n%s", code, wantCode, out)
	}
	for _, want := range wants {
		if !strings.Contains(out, want) {
			e.t.Errorf("输出里缺少 %q:\n%s", want, out)
		}
	}
}

func TestEndToEnd(t *testing.T) {
	e := newE2E(t, map[string]string{"a.txt": "hello", "sub/b.txt": "world"})

	t.Run("login", func(t *testing.T) {
		code, out := e.run(t.Context(), "login")
		e.assert(code, out, exitOK, "用户码: ABCD", "https://openapi.baidu.com/device", "登录成功: nick", "/apps/cdsync")
		info, err := os.Stat(filepath.Join(os.Getenv("CDSYNC_CONFIG_DIR"), "token.json"))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("token.json 权限是 %o", info.Mode().Perm())
		}
	})

	t.Run("dry-run", func(t *testing.T) {
		code, out := e.copy("--dry-run")
		e.assert(code, out, exitOK, "DRY-RUN: 将上传 a.txt", "DRY-RUN: 将上传 sub/b.txt", "将上传 2 个", "未变化 0 个")
		// 加锁会建 manifests 目录；结束后锁文件被删掉，也不该留下清单。
		entries, err := os.ReadDir(filepath.Join(os.Getenv("CDSYNC_CONFIG_DIR"), "manifests"))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Errorf("dry-run 之后 manifests 目录应该是空的，发现了 %v", entries)
		}
	})

	t.Run("copy", func(t *testing.T) {
		code, out := e.copy()
		e.assert(code, out, exitOK, "上传 2 个 (10 B)", "未变化 0 个", "失败 0 个")
		if len(e.srv.uploaded) != 2 || !e.srv.uploaded["/apps/cdsync/sub/b.txt"] {
			t.Errorf("网盘上的文件: %v", e.srv.uploaded)
		}
	})

	t.Run("second copy skips unchanged", func(t *testing.T) {
		code, out := e.copy()
		e.assert(code, out, exitOK, "上传 0 个", "未变化 2 个")
	})

	t.Run("ls", func(t *testing.T) {
		var out, errOut strings.Builder
		if code := Main(t.Context(), []string{"ls", "bd:", "-l"}, &out, &errOut); code != exitOK {
			t.Fatalf("ls: %d %s", code, errOut.String())
		}
		modTime := time.Unix(1_700_000_000, 0).Format("2006-01-02 15:04")
		for _, want := range []string{modTime, "a.txt", "sub/"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("ls 输出里缺少 %q:\n%s", want, out.String())
			}
		}
		lsCode, lsOut := e.run(t.Context(), "ls", "bd:nope")
		e.assert(lsCode, lsOut, exitFailed, "不存在")
	})

	t.Run("about", func(t *testing.T) {
		code, out := e.run(t.Context(), "about")
		e.assert(code, out, exitOK, "总容量:  1.0 TiB", "已用:    1.0 GiB")
	})

	t.Run("failed file gives exit 1", func(t *testing.T) {
		write(t, filepath.Join(e.src, "fail.txt"), "x", time.Unix(1_700_000_000, 0))
		code, out := e.copy()
		e.assert(code, out, exitFailed, "以下 1 个文件复制失败", "fail.txt:", "失败 1 个")
	})

	t.Run("second process on same binding is refused", func(t *testing.T) {
		os.Remove(filepath.Join(e.src, "fail.txt"))
		key := manifest.Key("42", e2eSrc(t, e.src), "bd:")
		release, err := manifest.AcquireLock(filepath.Join(os.Getenv("CDSYNC_CONFIG_DIR"), "manifests", key+".lock"))
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		code, out := e.copy()
		e.assert(code, out, exitCannotStart, "另一个 cdsync")
	})

	t.Run("logout", func(t *testing.T) {
		code, out := e.run(t.Context(), "logout")
		e.assert(code, out, exitOK, "已登出")
		code, out = e.copy()
		e.assert(code, out, exitCannotStart, "cdsync login")
	})
}
