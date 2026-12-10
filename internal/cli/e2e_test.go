package cli

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"cdsync/internal/baidu"
)

// fakeBaidu 模拟开放平台的 OAuth 端点和 cdsync 用到的网盘接口。
type fakeBaidu struct {
	mu        sync.Mutex
	polls     int
	uploaded  map[string]remoteFile // 目标路径 → 文件
	lists     []string              // 列举和 MkdirAll 探测过的目录，按请求的先后
	listFail  string                // 设成某个目录后，列举它一律失败
	listDelay time.Duration         // 大于 0 时，每次列举都先停这么久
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
	case q.Get("method") == "list" && q.Get("dir") == f.listFail:
		json(`{"errno":-6,"errmsg":"access denied"}`)
	case q.Get("method") == "list":
		time.Sleep(f.listDelay)
		f.lists = append(f.lists, q.Get("dir"))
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
		f.uploaded[p] = remoteFile{size: r.Form.Get("size"), mtime: r.Form.Get("local_mtime")}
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
	srv := &fakeBaidu{uploaded: map[string]remoteFile{}}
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

// lineWith 返回输出里以 prefix 开头的那一行。耗时的数值不参加断言。
func lineWith(t *testing.T, out, prefix string) string {
	t.Helper()
	for line := range strings.SplitSeq(out, "\n") {
		if strings.HasPrefix(line, prefix) {
			return line
		}
	}
	t.Fatalf("输出里没有以 %q 开头的行:\n%s", prefix, out)
	return ""
}

// timingLine 返回输出里的耗时行。耗时的数值不参加断言。
func timingLine(t *testing.T, out string) string {
	t.Helper()
	return lineWith(t, out, "耗时: ")
}

// seconds 解析 s 开头的用时（“0.4 秒……”），单位是秒。数值只用来比较相对关系。
func seconds(t *testing.T, s string) float64 {
	t.Helper()
	sec, _, _ := strings.Cut(s, " 秒")
	f, err := strconv.ParseFloat(sec, 64)
	if err != nil {
		t.Fatalf("解析用时 %q: %v", s, err)
	}
	return f
}

// assertSegments 断言耗时行恰好由 want 这些段按顺序组成，没有别的段。
func assertSegments(t *testing.T, line string, want ...string) {
	t.Helper()
	segs := strings.Split(strings.TrimPrefix(line, "耗时: "), "，")
	if len(segs) != len(want) {
		t.Fatalf("耗时行有 %d 段，want %d: %s", len(segs), len(want), line)
	}
	for i, seg := range segs {
		if !strings.HasPrefix(seg, want[i]+" ") {
			t.Errorf("耗时行第 %d 段是 %q，应以 %q 开头: %s", i+1, seg, want[i], line)
		}
	}
}

func assertTiming(t *testing.T, out string, want ...string) {
	t.Helper()
	assertSegments(t, timingLine(t, out), want...)
}

// assertListed 断言耗时行里写出的列举的目录数。
func assertListed(t *testing.T, out string, want int) {
	t.Helper()
	if s := fmt.Sprintf("（列举 %d 个目录）", want); !strings.Contains(timingLine(t, out), s) {
		t.Errorf("耗时行里缺少 %q", s)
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
		// 配置目录里只该有令牌
		entries, err := os.ReadDir(os.Getenv("CDSYNC_CONFIG_DIR"))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Name() != "token.json" {
			t.Errorf("dry-run 之后配置目录里只该有 token.json，发现了 %v", entries)
		}
		// 目标是空的：只列一次应用目录，sub 不在它的子目录里，就是空的，不用再问。
		if got := strings.Join(e.srv.lists, ","); got != "/apps/cdsync" {
			t.Errorf("目标为空时列举的目录: %s", got)
		}
		// dry-run 没有上传，也就没有上传的耗时。
		assertTiming(t, out, "扫描源", "比对目标", "共")
	})

	t.Run("copy", func(t *testing.T) {
		code, out := e.copy()
		e.assert(code, out, exitOK, "上传 2 个 (10 B)", "未变化 0 个", "失败 0 个")
		if len(e.srv.uploaded) != 2 {
			t.Errorf("网盘上的文件: %v", e.srv.uploaded)
		}
		// 上传时带上本地修改时间（秒），之后的比对靠它。
		if b := e.srv.uploaded["/apps/cdsync/sub/b.txt"]; b.size != "5" || b.mtime != "1700000000" {
			t.Errorf("sub/b.txt 上传时的样子: %+v", b)
		}
		// 目标是空的：只列举了应用目录。
		assertTiming(t, out, "扫描源", "比对目标", "上传", "共")
		assertListed(t, out, 1)
	})

	t.Run("second copy skips unchanged", func(t *testing.T) {
		e.srv.lists = nil
		code, out := e.copy()
		e.assert(code, out, exitOK, "上传 0 个", "未变化 2 个")
		// 目标上有了 sub：应用目录列出它之后，再列它来比对文件。
		if got := strings.Join(e.srv.lists, ","); got != "/apps/cdsync,/apps/cdsync/sub" {
			t.Errorf("目标上都有时列举的目录: %s", got)
		}
		// 没有文件要上传，上传一段仍然打印。
		assertTiming(t, out, "扫描源", "比对目标", "上传", "共")
		assertListed(t, out, 2)
		// 没有文件要上传时传输行照常给出，没有传任何字节，速度是 0。
		e.assert(code, out, exitOK, "已传输: 0 B / 0 B，已上传 0 个，失败 0，跳过 0，用时 ", "，速度 0 B/s")
	})

	t.Run("file removed on target is uploaded again", func(t *testing.T) {
		delete(e.srv.uploaded, "/apps/cdsync/a.txt")
		code, out := e.copy()
		e.assert(code, out, exitOK, "上传 1 个", "未变化 1 个")
		if _, ok := e.srv.uploaded["/apps/cdsync/a.txt"]; !ok {
			t.Error("a.txt 应该被重新上传")
		}
	})

	t.Run("transfer line times only the upload", func(t *testing.T) {
		// 每次列举都慢一些。传输行的用时若把比对目标也算进去，就不会小于耗时行里比对目标的耗时。
		write(t, filepath.Join(e.src, "timed.txt"), "t", time.Unix(1_700_000_000, 0))
		e.srv.listDelay = 200 * time.Millisecond
		defer func() { e.srv.listDelay = 0 }()
		code, out := e.copy()
		e.assert(code, out, exitOK, "已传输: 1 B / 1 B，已上传 1 个，失败 0，跳过 0，用时 ", "，速度 ")
		_, upload, _ := strings.Cut(lineWith(t, out, "已传输: "), "，用时 ")
		_, compare, _ := strings.Cut(timingLine(t, out), "比对目标 ")
		if seconds(t, upload) >= seconds(t, compare) {
			t.Errorf("传输行的用时（%s）不该包含比对目标（%s）:\n%s", upload, compare, out)
		}
	})

	t.Run("listing failure gives exit 2 and uploads nothing", func(t *testing.T) {
		write(t, filepath.Join(e.src, "new.txt"), "n", time.Unix(1_700_000_000, 0))
		e.srv.listFail = "/apps/cdsync"
		defer func() { e.srv.listFail = "" }()
		code, out := e.copy()
		e.assert(code, out, exitCannotStart, "无法比对目标", "/apps/cdsync")
		if strings.Contains(out, "复制完成") {
			t.Errorf("没有开始复制，不该打印结算: %s", out)
		}
		if strings.Contains(out, "耗时:") {
			t.Errorf("没有开始复制，不该打印耗时行: %s", out)
		}
		if _, ok := e.srv.uploaded["/apps/cdsync/new.txt"]; ok {
			t.Error("列举失败时不应该上传任何文件")
		}
	})

	t.Run("dry-run listing failure also gives exit 2", func(t *testing.T) {
		e.srv.listFail = "/apps/cdsync"
		defer func() { e.srv.listFail = "" }()
		code, out := e.copy("--dry-run")
		e.assert(code, out, exitCannotStart, "无法比对目标")
		if strings.Contains(out, "耗时:") {
			t.Errorf("没有开始复制，不该打印耗时行: %s", out)
		}
		if strings.Contains(out, "DRY-RUN: 将上传") {
			t.Errorf("列举失败时不该列出要传的文件: %s", out)
		}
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
		assertTiming(t, out, "扫描源", "比对目标", "上传", "共")
	})

	t.Run("logout", func(t *testing.T) {
		code, out := e.run(t.Context(), "logout")
		e.assert(code, out, exitOK, "已登出")
		code, out = e.copy()
		e.assert(code, out, exitCannotStart, "cdsync login")
	})
}

func TestEndToEndEmptyFile(t *testing.T) {
	e := newE2E(t, map[string]string{"empty.txt": ""})
	if code, out := e.run(t.Context(), "login"); code != exitOK {
		t.Fatalf("login: %d %s", code, out)
	}

	code, out := e.copy()
	e.assert(code, out, exitOK, "上传 1 个 (0 B)", "未变化 0 个", "失败 0 个")
	if f := e.srv.uploaded["/apps/cdsync/empty.txt"]; f.size != "0" || f.mtime != "1700000000" {
		t.Errorf("empty.txt 上传时的样子: %+v", f)
	}

	// 二次复制时，目标上的 0 字节文件应该被认作未变化。
	code, out = e.copy()
	e.assert(code, out, exitOK, "上传 0 个", "未变化 1 个")
}

func TestEndToEndMaxSize(t *testing.T) {
	e := newE2E(t, map[string]string{"small.txt": "12345", "big.bin": "123456"})
	if code, out := e.run(t.Context(), "login"); code != exitOK {
		t.Fatalf("login: %d %s", code, out)
	}

	t.Run("dry-run filters by size", func(t *testing.T) {
		code, out := e.copy("--dry-run", "--max-size", "5B")
		e.assert(code, out, exitOK, "DRY-RUN: 将上传 small.txt", "将上传 1 个", "被过滤 1 个（超过大小规则 1 个）")
		if strings.Contains(out, "big.bin") {
			t.Errorf("超过大小规则的文件不该出现在 dry-run 里:\n%s", out)
		}
	})

	t.Run("copy filters by size", func(t *testing.T) {
		code, out := e.copy("--max-size", "5B")
		e.assert(code, out, exitOK, "上传 1 个 (5 B)", "被过滤 1 个（超过大小规则 1 个）")
		if _, ok := e.srv.uploaded["/apps/cdsync/big.bin"]; ok {
			t.Error("超过大小规则的文件不该上传")
		}
	})

	t.Run("off means no limit", func(t *testing.T) {
		code, out := e.copy("--max-size", "off")
		e.assert(code, out, exitOK, "上传 1 个 (6 B)")
	})

	t.Run("filtered file is not compared against target", func(t *testing.T) {
		// big.bin 已经在目标上了，但被大小规则挡在比对之前，所以算被过滤而不是未变化。
		code, out := e.copy("--max-size", "5B")
		e.assert(code, out, exitOK, "上传 0 个", "未变化 1 个", "被过滤 1 个（超过大小规则 1 个）")
	})

	t.Run("invalid value gives exit 2", func(t *testing.T) {
		code, out := e.copy("--max-size", "1X")
		e.assert(code, out, exitCannotStart, `--max-size 的值 "1X" 无效`)
	})

	t.Run("empty value gives exit 2", func(t *testing.T) {
		code, out := e.copy("--max-size=")
		e.assert(code, out, exitCannotStart, "--max-size 的值不能为空")
	})
}

func TestEndToEndCheckers(t *testing.T) {
	e := newE2E(t, map[string]string{"a.txt": "hello", "sub/b.txt": "world"})
	if code, out := e.run(t.Context(), "login"); code != exitOK {
		t.Fatalf("login: %d %s", code, out)
	}

	t.Run("help mentions checkers", func(t *testing.T) {
		code, out := e.run(t.Context(), "--help")
		e.assert(code, out, exitOK, "--checkers N", "并发比对目标目录数，默认 8，取值 1-32")
	})

	t.Run("copy with checkers", func(t *testing.T) {
		code, out := e.copy("--checkers", "4")
		e.assert(code, out, exitOK, "上传 2 个 (10 B)", "未变化 0 个", "失败 0 个")
	})
}
