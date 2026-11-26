package copier

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"cdsync/internal/backend"
	"cdsync/internal/manifest"
)

// fakeBackend 记录调用，并按远端路径依次返回预设的错误。
type fakeBackend struct {
	mu      sync.Mutex
	errs    map[string][]error
	hook    func(localPath string) // 上传时执行的回调，用来模拟文件被修改等情形
	uploads []string
	mkdirs  []string
}

func (f *fakeBackend) MkdirAll(_ context.Context, dir string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mkdirs = append(f.mkdirs, dir)
	return nil
}

func (f *fakeBackend) Upload(_ context.Context, _, remote string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.uploads = append(f.uploads, remote)
	err := error(nil)
	if q := f.errs[remote]; len(q) > 0 {
		err, f.errs[remote] = q[0], q[1:]
	}
	if f.hook != nil {
		f.hook(remote)
	}
	return err
}

const remoteBase = "/apps/cdsync"

// fixture 建一个源目录和一份对应的清单。
type fixture struct {
	src      string
	be       *fakeBackend
	manifest string
}

func newFixture(t *testing.T, files map[string]string) *fixture {
	t.Helper()
	src := t.TempDir()
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for i, name := range names {
		write(t, filepath.Join(src, filepath.FromSlash(name)), files[name], time.Unix(int64(1_700_000_000+i), 0))
	}
	return &fixture{src: src, be: &fakeBackend{errs: map[string][]error{}}, manifest: filepath.Join(t.TempDir(), "m.json")}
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

func (fx *fixture) load(t *testing.T) *manifest.Manifest {
	t.Helper()
	m, err := manifest.Load(fx.manifest, fx.src, "bd:", "acct")
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func (fx *fixture) run(t *testing.T, opt Options) *Stats {
	t.Helper()
	if opt.Out == nil {
		opt.Out = &strings.Builder{}
	}
	if opt.Transfers == 0 {
		opt.Transfers = 3
	}
	st, err := Run(context.Background(), fx.be, fx.load(t), fx.src, remoteBase, opt)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return st
}

func TestRun_UploadsEverythingThenSkipsUnchanged(t *testing.T) {
	fx := newFixture(t, map[string]string{"a.txt": "hello", "sub/b.txt": "world"})
	st := fx.run(t, Options{})
	if st.Uploaded != 2 || st.Unchanged != 0 || st.Failed != 0 {
		t.Fatalf("第一次: %+v", st)
	}
	sort.Strings(fx.be.uploads)
	if got := strings.Join(fx.be.uploads, ","); got != "/apps/cdsync/a.txt,/apps/cdsync/sub/b.txt" {
		t.Errorf("上传的远端路径: %s", got)
	}
	if len(fx.be.mkdirs) != 2 {
		t.Errorf("每个文件上传前都应确保父目录存在，MkdirAll 调用了 %d 次", len(fx.be.mkdirs))
	}

	st = fx.run(t, Options{})
	if st.Uploaded != 0 || st.Unchanged != 2 || len(fx.be.uploads) != 2 {
		t.Fatalf("第二次应该全部跳过: %+v", st)
	}
}

func TestRun_OnlyChangedSizeOrMtimeTriggersUpload(t *testing.T) {
	fx := newFixture(t, map[string]string{"a.txt": "hello", "b.txt": "world"})
	fx.run(t, Options{})
	// 大小相同、修改时间不同
	write(t, filepath.Join(fx.src, "a.txt"), "howdy", time.Unix(1_800_000_000, 0))
	// 内容和修改时间都没变，只是重新写入
	b := filepath.Join(fx.src, "b.txt")
	info, _ := os.Stat(b)
	write(t, b, "world", info.ModTime())

	st := fx.run(t, Options{})
	if st.Uploaded != 1 || st.Unchanged != 1 {
		t.Fatalf("%+v", st)
	}
	if got := fx.be.uploads[len(fx.be.uploads)-1]; got != "/apps/cdsync/a.txt" {
		t.Errorf("上传的是 %s", got)
	}
}

func TestRun_PrunesVanishedFiles(t *testing.T) {
	fx := newFixture(t, map[string]string{"a.txt": "a", "b.txt": "b"})
	fx.run(t, Options{})
	os.Remove(filepath.Join(fx.src, "b.txt"))

	fx.run(t, Options{})
	m := fx.load(t)
	if _, ok := m.Get("b.txt"); ok {
		t.Error("源里已删除的文件应该从清单移除")
	}
	if _, ok := m.Get("a.txt"); !ok {
		t.Error("仍然存在的文件不应该被移除")
	}
	// 重新出现时算未记录，会被再次上传。
	write(t, filepath.Join(fx.src, "b.txt"), "b", time.Unix(1_700_000_000, 0))
	if st := fx.run(t, Options{}); st.Uploaded != 1 {
		t.Errorf("重新出现的文件应该被上传: %+v", st)
	}
}

func TestRun_FailureIsRecordedAndDoesNotStopOthers(t *testing.T) {
	fx := newFixture(t, map[string]string{"a.txt": "a", "b.txt": "b"})
	fx.be.errs["/apps/cdsync/b.txt"] = []error{errors.New("boom")}
	st := fx.run(t, Options{})
	if st.Uploaded != 1 || st.Failed != 1 {
		t.Fatalf("%+v", st)
	}
	if len(st.Failures) != 1 || st.Failures[0] != "b.txt: boom" {
		t.Errorf("失败清单 = %v", st.Failures)
	}
	if _, ok := fx.load(t).Get("b.txt"); ok {
		t.Error("失败的文件不应该写进清单")
	}
}

func TestRun_OverSizeIsSkipped(t *testing.T) {
	fx := newFixture(t, map[string]string{"big.iso": "x"})
	fx.be.errs["/apps/cdsync/big.iso"] = []error{
		&backend.Error{Kind: backend.KindOverSize, Err: errors.New("超过百度账号的单文件上限")},
	}
	var out strings.Builder
	st := fx.run(t, Options{Out: &out})
	if st.Skipped != 1 || st.Failed != 0 || st.Uploaded != 0 {
		t.Fatalf("%+v", st)
	}
	if !strings.Contains(out.String(), "跳过 big.iso") {
		t.Errorf("跳过时应该给出警告，输出是 %q", out.String())
	}
}

func rateLimited() error {
	return &backend.Error{Kind: backend.KindRateLimited, Err: errors.New("limited")}
}

func TestRun_RateLimitPausesThenRetries(t *testing.T) {
	old := rateLimitBackoff
	rateLimitBackoff = time.Millisecond
	t.Cleanup(func() { rateLimitBackoff = old })

	fx := newFixture(t, map[string]string{"a.txt": "a"})
	fx.be.errs["/apps/cdsync/a.txt"] = []error{rateLimited(), rateLimited()}
	if st := fx.run(t, Options{Transfers: 1}); st.Uploaded != 1 || len(fx.be.uploads) != 3 {
		t.Fatalf("限流两次后应该第 3 次成功: %+v, 上传 %d 次", st, len(fx.be.uploads))
	}

	fx = newFixture(t, map[string]string{"a.txt": "a"})
	fx.be.errs["/apps/cdsync/a.txt"] = []error{rateLimited(), rateLimited(), rateLimited(), rateLimited(), rateLimited(), rateLimited(), rateLimited()}
	st := fx.run(t, Options{Transfers: 1})
	if st.Failed != 1 || len(fx.be.uploads) != 6 {
		t.Fatalf("最多重试 5 次: %+v, 上传 %d 次", st, len(fx.be.uploads))
	}
}

func TestRun_FileModifiedDuringUploadFails(t *testing.T) {
	fx := newFixture(t, map[string]string{"a.txt": "v1"})
	fx.be.hook = func(string) {
		write(t, filepath.Join(fx.src, "a.txt"), "v2", time.Unix(1_900_000_000, 0))
	}
	st := fx.run(t, Options{Transfers: 1})
	if st.Failed != 1 || st.Uploaded != 0 {
		t.Fatalf("%+v", st)
	}
	if _, ok := fx.load(t).Get("a.txt"); ok {
		t.Error("复制期间被修改的文件不应该写进清单")
	}
}

func TestRun_DryRunChangesNothing(t *testing.T) {
	fx := newFixture(t, map[string]string{"a.txt": "a"})
	var out strings.Builder
	st := fx.run(t, Options{DryRun: true, Out: &out})
	if st.Planned != 1 || st.Uploaded != 0 || len(fx.be.uploads) != 0 {
		t.Fatalf("%+v", st)
	}
	if !strings.Contains(out.String(), "DRY-RUN: 将上传 a.txt") {
		t.Errorf("dry-run 输出 = %q", out.String())
	}
	if _, err := os.Stat(fx.manifest); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("dry-run 不应该写清单，stat 得到 %v", err)
	}
}

func TestRun_InterruptedKeepsCompletedProgress(t *testing.T) {
	fx := newFixture(t, map[string]string{"a.txt": "a", "b.txt": "b", "c.txt": "c"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fx.be.hook = func(string) { cancel() }

	st, err := Run(ctx, fx.be, fx.load(t), fx.src, remoteBase, Options{Transfers: 1, Out: &strings.Builder{}})
	if err != nil {
		t.Fatal(err)
	}
	if st.Uploaded != 1 || st.Failed != 0 {
		t.Fatalf("中断后不该再开始新的上传: %+v", st)
	}
	m := fx.load(t)
	if _, ok := m.Get("a.txt"); !ok {
		t.Error("中断前已成功的文件应该留在清单里")
	}
	if _, ok := m.Get("b.txt"); ok {
		t.Error("没上传的文件不应该出现在清单里")
	}
}

func TestRun_FiltersAndSkipsSymlinks(t *testing.T) {
	fx := newFixture(t, map[string]string{
		"a.txt": "a", "photo.jpg": "p", "cache/old.bin": "o", "notes.md": "n",
	})
	link := filepath.Join(fx.src, "a.link")
	if err := os.Symlink(filepath.Join(fx.src, "a.txt"), link); err != nil {
		t.Skipf("无法创建符号链接: %v", err)
	}
	filter, err := NewFilter([]string{"*.txt"}, []string{"cache/"})
	if err != nil {
		t.Fatal(err)
	}

	st := fx.run(t, Options{Filter: filter})
	// 符号链接、cache 目录（整棵算一个）、photo.jpg、notes.md
	if st.Uploaded != 1 || st.Filtered != 4 {
		t.Fatalf("%+v", st)
	}
	if got := fx.be.uploads[0]; got != "/apps/cdsync/a.txt" {
		t.Errorf("上传的是 %s", got)
	}
}

func TestRun_DoesNotPruneWhenScanIsIncomplete(t *testing.T) {
	fx := newFixture(t, map[string]string{"a.txt": "a", "locked/b.txt": "b"})
	fx.run(t, Options{})
	// 让 locked 目录读不了；b.txt 没被扫到，不能据此判定它已不存在。
	os.Chmod(filepath.Join(fx.src, "locked"), 0o000)
	t.Cleanup(func() { os.Chmod(filepath.Join(fx.src, "locked"), 0o700) })
	if os.Geteuid() == 0 {
		t.Skip("root 可以读取任何目录")
	}

	st := fx.run(t, Options{})
	if st.Failed == 0 {
		t.Fatalf("读不了的目录应该算作失败: %+v", st)
	}
	if _, ok := fx.load(t).Get("locked/b.txt"); !ok {
		t.Error("扫描不完整时不应该清理清单")
	}
}

func TestFormatDuration(t *testing.T) {
	for in, want := range map[time.Duration]string{
		400 * time.Millisecond: "0.4 秒",
		59 * time.Second:       "59.0 秒",
		80 * time.Second:       "1 分 20 秒",
	} {
		if got := formatDuration(in); got != want {
			t.Errorf("formatDuration(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestHumanBytes(t *testing.T) {
	for in, want := range map[int64]string{0: "0 B", 1023: "1023 B", 1024: "1.0 KiB", 1536: "1.5 KiB", 5 * 1 << 20: "5.0 MiB", 3 << 30: "3.0 GiB"} {
		if got := HumanBytes(in); got != want {
			t.Errorf("HumanBytes(%d) = %s, want %s", in, got, want)
		}
	}
}

func TestReportProgress_AlwaysPrintsFinalLine(t *testing.T) {
	var out strings.Builder
	var total atomic.Int64
	total.Store(10)
	c := &counter{}
	c.add(func(s *Stats) {
		s.Bytes = 10
		s.Uploaded = 1
	})
	stop, finished := make(chan struct{}), make(chan struct{})
	go reportProgress(stop, finished, &display{out: &out, live: true}, &total, c, time.Now())
	close(stop)
	<-finished
	got := out.String()
	// 运行再快、一次 tick 都没等到，也要有结算行，并且把之前的进度行擦掉。
	if !strings.HasPrefix(got, "传输中: 10 B / 10 B") || !strings.Contains(got, "\x1b[1A\r\x1b[J已传输: 10 B / 10 B，已上传 1 个，失败 0，跳过 0，用时 0.0 秒，速度 ") || !strings.HasSuffix(got, "\n") {
		t.Errorf("进度输出 = %q", got)
	}
}

// lockedBuffer 是可以边写边读的缓冲，供进度测试在另一个协程写入时取样。
type lockedBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestReportProgress_UpdatesWhileRunning(t *testing.T) {
	var out lockedBuffer
	var total atomic.Int64
	total.Store(20)
	c := &counter{}
	stop, finished := make(chan struct{}), make(chan struct{})
	go reportProgress(stop, finished, &display{out: &out, live: true}, &total, c, time.Now())
	defer func() {
		close(stop)
		<-finished
	}()
	// 等到第一行出现，再让一个文件完成，确认下一次 tick 会写出新的一行。
	waitFor := func(want string) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for !strings.Contains(out.String(), want) {
			if time.Now().After(deadline) {
				t.Fatalf("进度输出里一直没有 %q: %q", want, out.String())
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	waitFor("已上传 0 个")
	c.add(func(s *Stats) {
		s.Bytes = 20
		s.Uploaded = 1
	})
	waitFor("已上传 1 个")
}

func TestDisplay_LiveKeepsFileLinesAndPinsProgress(t *testing.T) {
	var out strings.Builder
	d := &display{out: &out, live: true}
	d.redraw = func() { d.draw("进度 1", "  正在复制 a") }
	d.refresh()

	// 一个文件完成：进度区让位，文件行留在屏幕上，进度区画到它下面。
	d.show(fileStatus{rel: "a.txt", size: 2048, elapsed: time.Second})
	if got := out.String(); got != "进度 1\n  正在复制 a\n\x1b[2A\r\x1b[J"+fileLine(fileStatus{rel: "a.txt", size: 2048, elapsed: time.Second})+"\n进度 1\n  正在复制 a\n" {
		t.Errorf("终端输出 = %q", got)
	}
	if got := fileLine(fileStatus{rel: "a.txt", size: 2048, elapsed: time.Second}); got != "a.txt  2.0 KiB  用时 1.0 秒  2.0 KiB/s" {
		t.Errorf("文件行 = %q", got)
	}
}

func TestFileLine_FailureAndSkip(t *testing.T) {
	boom := errors.New("boom")
	if got := fileLine(fileStatus{rel: "a", err: boom}); got != "失败 a: boom" {
		t.Errorf("%q", got)
	}
	oversize := &backend.Error{Kind: backend.KindOverSize, Err: errors.New("太大")}
	if got := fileLine(fileStatus{rel: "big", err: oversize}); got != "跳过 big: 太大" {
		t.Errorf("%q", got)
	}
}

func TestRun_ProgressWithoutFlag(t *testing.T) {
	fx := newFixture(t, map[string]string{"a.txt": "a", "sub/b.txt": "b"})
	var out strings.Builder
	// Out 不是终端：每个文件一行，最后留一行结算，没有就地刷新的进度行。
	fx.run(t, Options{Out: &out})
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "a.txt  1 B  用时 ") || !strings.HasPrefix(lines[1], "sub/b.txt  1 B  用时 ") ||
		!strings.HasPrefix(lines[2], "已传输: 2 B / 2 B，已上传 2 个，失败 0，跳过 0") {
		t.Errorf("输出到非终端时每个文件一行加一行结算，得到 %q", lines)
	}

	// dry-run 逐个打印文件名，不夹进度行。
	out.Reset()
	fx.run(t, Options{DryRun: true, Out: &out})
	if strings.Contains(out.String(), "传输") {
		t.Errorf("dry-run 不应该有进度行: %q", out.String())
	}
}
