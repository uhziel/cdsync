package copier

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"cdsync/internal/backend"
)

// fakeBackend 模拟网盘：remote 是目标上现有的目录 → 其中的文件，键就是目标上存在的目录。
// 它记录调用，并按目标目录（列举）或远端路径（上传）依次返回预设的错误。
type fakeBackend struct {
	mu        sync.Mutex
	remote    map[string]map[string]backend.File // 目标目录 → 其中的文件
	listErrs  map[string][]error
	errs      map[string][]error
	mkdirErrs map[string][]error     // 按远端路径依次返回预设的错误
	hook      func(localPath string) // 上传时执行的回调，用来模拟文件被修改等情形
	listHook  func(dir string)       // 列举时执行的回调
	uploads   []string
	mkdirs    []string
	lists     []string
}

func (f *fakeBackend) MkdirAll(_ context.Context, dir string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mkdirs = append(f.mkdirs, dir)
	f.mkdir(dir)
	if q := f.mkdirErrs[dir]; len(q) > 0 {
		f.mkdirErrs[dir] = q[1:]
		return q[0]
	}
	return nil
}

func (f *fakeBackend) List(ctx context.Context, dir string) (map[string]backend.File, map[string]bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lists = append(f.lists, dir)
	if f.listHook != nil {
		f.listHook(dir)
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if q := f.listErrs[dir]; len(q) > 0 {
		f.listErrs[dir] = q[1:]
		return nil, nil, q[0]
	}
	subdirs := map[string]bool{}
	for d := range f.remote {
		if path.Dir(d) == dir {
			subdirs[path.Base(d)] = true
		}
	}
	return f.remote[dir], subdirs, nil
}

func (f *fakeBackend) Upload(_ context.Context, localPath, remote string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.uploads = append(f.uploads, remote)
	var err error
	if q := f.errs[remote]; len(q) > 0 {
		err, f.errs[remote] = q[0], q[1:]
	}
	if err == nil {
		// 网盘记下的是上传开始时文件的样子。
		if info, statErr := os.Stat(localPath); statErr != nil {
			err = statErr
		} else {
			f.put(remote, backend.File{Size: info.Size(), ModTime: info.ModTime().Unix()})
		}
	}
	if f.hook != nil {
		f.hook(remote)
	}
	return err
}

func (f *fakeBackend) put(remote string, file backend.File) {
	dir, base := path.Split(remote)
	dir = strings.TrimSuffix(dir, "/")
	f.mkdir(dir)
	f.remote[dir][base] = file
}

// mkdir 记下目录在目标上存在，它的各级上级目录也随之存在。调用方须持有 f.mu。
func (f *fakeBackend) mkdir(dir string) {
	for {
		if f.remote[dir] == nil {
			f.remote[dir] = map[string]backend.File{}
		}
		if dir == remoteBase || dir == "/" {
			return
		}
		dir = path.Dir(dir)
	}
}

func (f *fakeBackend) get(remote string) (backend.File, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	dir, base := path.Split(remote)
	file, ok := f.remote[strings.TrimSuffix(dir, "/")][base]
	return file, ok
}

func (f *fakeBackend) remove(remote string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	dir, base := path.Split(remote)
	delete(f.remote[strings.TrimSuffix(dir, "/")], base)
}

// removeDir 把目录连同其中的文件从目标上去掉。
func (f *fakeBackend) removeDir(dir string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for d := range f.remote {
		if d == dir || strings.HasPrefix(d, dir+"/") {
			delete(f.remote, d)
		}
	}
}

func (f *fakeBackend) set(remote string, file backend.File) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.put(remote, file)
}

const remoteBase = "/apps/cdsync"

// fixture 建一个源目录和一个空的目标。
type fixture struct {
	src string
	be  *fakeBackend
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
	be := &fakeBackend{
		remote:    map[string]map[string]backend.File{},
		listErrs:  map[string][]error{},
		errs:      map[string][]error{},
		mkdirErrs: map[string][]error{},
	}
	return &fixture{src: src, be: be}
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

func (fx *fixture) run(t *testing.T, opt Options) (*Stats, error) {
	t.Helper()
	if opt.Out == nil {
		opt.Out = &strings.Builder{}
	}
	if opt.Transfers == 0 {
		opt.Transfers = 3
	}
	return Run(t.Context(), fx.be, fx.src, remoteBase, opt)
}

func (fx *fixture) mustRun(t *testing.T, opt Options) *Stats {
	t.Helper()
	st, err := fx.run(t, opt)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return st
}

func (fx *fixture) resetCalls() {
	fx.be.mu.Lock()
	fx.be.lists, fx.be.uploads, fx.be.mkdirs = nil, nil, nil
	fx.be.mu.Unlock()
}

func TestRun_UploadsEverythingThenSkipsUnchanged(t *testing.T) {
	fx := newFixture(t, map[string]string{"a.txt": "hello", "sub/b.txt": "world"})
	st := fx.mustRun(t, Options{})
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
	// 目标是空的：列一次应用目录就知道 sub 不存在，不用再问它。
	if got := strings.Join(fx.be.lists, ","); got != remoteBase {
		t.Errorf("列举的目标目录: %s", got)
	}

	st = fx.mustRun(t, Options{})
	if st.Uploaded != 0 || st.Unchanged != 2 || len(fx.be.uploads) != 2 {
		t.Fatalf("第二次应该全部跳过: %+v", st)
	}
	// 目标上有了 sub：应用目录列出它之后，再列它来比对文件。
	if got := strings.Join(fx.be.lists, ","); got != remoteBase+","+remoteBase+","+remoteBase+"/sub" {
		t.Errorf("列举的目标目录: %s", got)
	}
}

func TestRun_ListingFollowsExistingDirectories(t *testing.T) {
	files := map[string]string{"p/1.txt": "1", "q/2.txt": "2", "r/s/3.txt": "3"}
	// 应用目录下面没有直接放着文件，但有 p、q 两个以上要确认的子目录：列它一次就知道
	// 目标是空的。r 自己没有文件要比、只有 s 一个子目录，r 和 s 都不用去问。
	fx := newFixture(t, files)
	fx.mustRun(t, Options{})
	if got := strings.Join(fx.be.lists, ","); got != remoteBase {
		t.Errorf("目标是空的时列举的目录: %s", got)
	}

	// 目标上都有了：有文件要比的目录各列一次，r 没有文件要比、只有 s 一个子目录，不列它。
	// 同一层的目录是并发列的，先后不定，比较前先排序。
	fx.resetCalls()
	if st := fx.mustRun(t, Options{}); st.Uploaded != 0 || st.Unchanged != 3 {
		t.Fatalf("%+v", st)
	}
	slices.Sort(fx.be.lists)
	if got := strings.Join(fx.be.lists, ","); got != remoteBase+","+remoteBase+"/p,"+remoteBase+"/q,"+remoteBase+"/r/s" {
		t.Errorf("目标上都有时列举的目录: %s", got)
	}

	// p 在目标上被删了：应用目录列不出它，它就是空的，不再去问，里面的文件直接重传。
	fx.be.removeDir(remoteBase + "/p")
	fx.resetCalls()
	if st := fx.mustRun(t, Options{}); st.Uploaded != 1 || st.Unchanged != 2 {
		t.Fatalf("%+v", st)
	}
	slices.Sort(fx.be.lists)
	if got := strings.Join(fx.be.lists, ","); got != remoteBase+","+remoteBase+"/q,"+remoteBase+"/r/s" {
		t.Errorf("p 被删后列举的目录: %s", got)
	}
	if got := fx.be.uploads[0]; got != remoteBase+"/p/1.txt" {
		t.Errorf("上传的是 %s", got)
	}

	// 单独一条链：源里没有文件直接放在应用目录和 r 里，只为有文件的那一层各问一次。
	fx = newFixture(t, map[string]string{"r/s/3.txt": "3"})
	fx.mustRun(t, Options{})
	if got := strings.Join(fx.be.lists, ","); got != remoteBase+"/r/s" {
		t.Errorf("单独一条链时列举的目录: %s", got)
	}
}

func TestRun_OnlyChangedSizeOrMtimeTriggersUpload(t *testing.T) {
	fx := newFixture(t, map[string]string{"a.txt": "hello", "b.txt": "world"})
	fx.mustRun(t, Options{})
	// 大小相同、修改时间不同
	write(t, filepath.Join(fx.src, "a.txt"), "howdy", time.Unix(1_800_000_000, 0))
	// 内容和修改时间都没变，只是重新写入
	b := filepath.Join(fx.src, "b.txt")
	info, _ := os.Stat(b)
	write(t, b, "world", info.ModTime())

	st := fx.mustRun(t, Options{})
	if st.Uploaded != 1 || st.Unchanged != 1 {
		t.Fatalf("%+v", st)
	}
	if got := fx.be.uploads[len(fx.be.uploads)-1]; got != "/apps/cdsync/a.txt" {
		t.Errorf("上传的是 %s", got)
	}
}

func TestRun_SubSecondPartOfMtimeIsIgnored(t *testing.T) {
	// 网盘上的修改时间只精确到秒，不到一秒的差异不算变化。
	fx := newFixture(t, map[string]string{"a.txt": "hello"})
	write(t, filepath.Join(fx.src, "a.txt"), "hello", time.Unix(1_700_000_000, 750_000_000))
	fx.mustRun(t, Options{})
	if st := fx.mustRun(t, Options{}); st.Uploaded != 0 || st.Unchanged != 1 {
		t.Errorf("纳秒部分不该影响判断: %+v", st)
	}
}

func TestRun_FileMissingOrDifferentOnTargetIsUploadedAgain(t *testing.T) {
	fx := newFixture(t, map[string]string{"a.txt": "a", "sub/b.txt": "bb"})
	fx.mustRun(t, Options{})

	// 目标上的文件被手动删了。
	fx.be.remove("/apps/cdsync/a.txt")
	if st := fx.mustRun(t, Options{}); st.Uploaded != 1 || st.Unchanged != 1 {
		t.Errorf("目标上少了的文件应该再传: %+v", st)
	}

	// 目标上的文件被手动换成了别的内容，大小对不上。
	fx.be.set("/apps/cdsync/sub/b.txt", backend.File{Size: 1, ModTime: 1_700_000_001})
	if st := fx.mustRun(t, Options{}); st.Uploaded != 1 || st.Unchanged != 1 {
		t.Errorf("目标上大小不同的文件应该再传: %+v", st)
	}
	if got := fx.be.uploads[len(fx.be.uploads)-1]; got != "/apps/cdsync/sub/b.txt" {
		t.Errorf("上传的是 %s", got)
	}

	// 源里的文件删掉又原样放回来：目标上有且一致，就不用再传。
	os.Remove(filepath.Join(fx.src, "a.txt"))
	if st := fx.mustRun(t, Options{}); st.Uploaded != 0 {
		t.Errorf("源里没有的文件不需要做任何事: %+v", st)
	}
	write(t, filepath.Join(fx.src, "a.txt"), "a", time.Unix(1_700_000_000, 0))
	if st := fx.mustRun(t, Options{}); st.Uploaded != 0 || st.Unchanged != 2 {
		t.Errorf("原样放回来的文件在目标上仍然一致，不该再传: %+v", st)
	}
}

func TestRun_FailureIsRecordedAndDoesNotStopOthers(t *testing.T) {
	fx := newFixture(t, map[string]string{"a.txt": "a", "b.txt": "b"})
	fx.be.errs["/apps/cdsync/b.txt"] = []error{errors.New("boom")}
	st := fx.mustRun(t, Options{})
	if st.Uploaded != 1 || st.Failed != 1 {
		t.Fatalf("%+v", st)
	}
	if len(st.Failures) != 1 || st.Failures[0] != "b.txt: boom" {
		t.Errorf("失败清单 = %v", st.Failures)
	}
	if _, ok := fx.be.get("/apps/cdsync/b.txt"); ok {
		t.Error("失败的文件不会出现在目标上")
	}
	if st := fx.mustRun(t, Options{}); st.Uploaded != 1 {
		t.Errorf("失败的文件下次应该再试: %+v", st)
	}
}

func TestRun_OverSizeIsSkipped(t *testing.T) {
	fx := newFixture(t, map[string]string{"big.iso": "x"})
	fx.be.errs["/apps/cdsync/big.iso"] = []error{
		&backend.Error{Kind: backend.KindOverSize, Err: errors.New("超过百度账号的单文件上限")},
	}
	var out strings.Builder
	st := fx.mustRun(t, Options{Out: &out})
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
	shortBackoff(t)

	fx := newFixture(t, map[string]string{"a.txt": "a"})
	fx.be.errs["/apps/cdsync/a.txt"] = []error{rateLimited(), rateLimited()}
	if st := fx.mustRun(t, Options{Transfers: 1}); st.Uploaded != 1 || len(fx.be.uploads) != 3 {
		t.Fatalf("限流两次后应该第 3 次成功: %+v, 上传 %d 次", st, len(fx.be.uploads))
	}

	fx = newFixture(t, map[string]string{"a.txt": "a"})
	fx.be.errs["/apps/cdsync/a.txt"] = []error{rateLimited(), rateLimited(), rateLimited(), rateLimited(), rateLimited(), rateLimited(), rateLimited()}
	st := fx.mustRun(t, Options{Transfers: 1})
	if st.Failed != 1 || len(fx.be.uploads) != 6 {
		t.Fatalf("最多重试 5 次: %+v, 上传 %d 次", st, len(fx.be.uploads))
	}
}

func TestRun_ListRateLimitPausesThenRetries(t *testing.T) {
	shortBackoff(t)

	fx := newFixture(t, map[string]string{"a.txt": "a"})
	fx.be.listErrs["/apps/cdsync"] = []error{rateLimited(), rateLimited()}
	if st := fx.mustRun(t, Options{}); st.Uploaded != 1 {
		t.Errorf("列举被限流两次后应该第 3 次成功: %+v", st)
	}
	if n := len(fx.be.lists); n != 3 {
		t.Errorf("列举请求了 %d 次, want 3", n)
	}
}

// shortBackoff 把限流后的暂停调到最短，免得测试真的等上几秒。
func shortBackoff(t *testing.T) {
	t.Helper()
	setBackoff(t, time.Millisecond)
}

func setBackoff(t *testing.T, d time.Duration) {
	t.Helper()
	old := rateLimitBackoff
	rateLimitBackoff = d
	t.Cleanup(func() { rateLimitBackoff = old })
}

// rateLimitLines 取出输出里所有限流行。同一时刻有多个请求被拒时顺序不定，比较前先排序。
func rateLimitLines(t *testing.T, out string) []string {
	t.Helper()
	var lines []string
	for line := range strings.SplitSeq(out, "\n") {
		if line, ok := strings.CutPrefix(line, "限流: "); ok {
			lines = append(lines, line)
		}
	}
	slices.Sort(lines)
	return lines
}

func TestRun_ListRateLimitIsReported(t *testing.T) {
	shortBackoff(t)
	for _, tc := range []struct {
		name   string
		dirs   []string // 被限流的目录
		giveUp bool     // 每个目录一直被限流，直到重试次数用尽
		want   []string
		abort  bool // 整次运行作废，返回 ErrListFailed
	}{
		{name: "应用目录本身", dirs: []string{remoteBase}, want: []string{"比对 .，暂停 0.0 秒后重试"}},
		{name: "子目录", dirs: []string{remoteBase + "/sub"}, want: []string{"比对 sub，暂停 0.0 秒后重试"}},
		{
			name: "多个请求被拒",
			dirs: []string{remoteBase, remoteBase + "/sub"},
			want: []string{"比对 .，暂停 0.0 秒后重试", "比对 sub，暂停 0.0 秒后重试"},
		},
		{
			name:   "重试次数用尽",
			dirs:   []string{remoteBase + "/sub"},
			giveUp: true,
			abort:  true,
			// 最后一次失败不输出限流行，整次运行作废。
			want: []string{
				"比对 sub，暂停 0.0 秒后重试", "比对 sub，暂停 0.0 秒后重试", "比对 sub，暂停 0.0 秒后重试",
				"比对 sub，暂停 0.0 秒后重试", "比对 sub，暂停 0.0 秒后重试",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// 先让目标上有了 sub，它才会被列举。
			fx := newFixture(t, map[string]string{"a.txt": "a", "sub/b.txt": "b"})
			fx.mustRun(t, Options{})
			for _, dir := range tc.dirs {
				errs := []error{rateLimited()}
				if tc.giveUp {
					errs = make([]error, maxRateLimitRetries+1)
					for i := range errs {
						errs[i] = rateLimited()
					}
				}
				fx.be.listErrs[dir] = errs
			}
			var out strings.Builder
			st, err := fx.run(t, Options{Out: &out})
			if tc.abort {
				if !errors.Is(err, ErrListFailed) {
					t.Fatalf("应该返回 ErrListFailed，得到 %v", err)
				}
			} else if err != nil || st.Uploaded != 0 {
				t.Fatalf("文件都没有变化: %+v, %v", st, err)
			}
			if tc.abort && st.RateLimits != nil {
				t.Errorf("整次运行作废，不该给出限流汇总: %+v", st.RateLimits)
			}
			if got := rateLimitLines(t, out.String()); !slices.Equal(got, tc.want) {
				t.Errorf("限流行 = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRun_ListFailureAbortsBeforeAnyUpload(t *testing.T) {
	shortBackoff(t)

	// sub 列举时一直被限流：重试 5 次后放弃。先让目标上有了这些目录，sub 才会被列举。
	fx := newFixture(t, map[string]string{"a.txt": "a", "sub/b.txt": "b"})
	fx.mustRun(t, Options{})
	fx.resetCalls()
	fx.be.listErrs["/apps/cdsync/sub"] = []error{rateLimited(), rateLimited(), rateLimited(), rateLimited(), rateLimited(), rateLimited(), rateLimited()}
	st, err := fx.run(t, Options{})
	assertListAborted(t, fx, st, err, "/apps/cdsync/sub")
	if n := len(fx.be.lists); n != 1+6 {
		t.Errorf("列举请求了 %d 次, want %d", n, 1+6)
	}

	// 其他错误不重试，同样整次作废。
	fx = newFixture(t, map[string]string{"a.txt": "a", "sub/b.txt": "b"})
	fx.be.listErrs[remoteBase] = []error{errors.New("boom")}
	st, err = fx.run(t, Options{})
	assertListAborted(t, fx, st, err, remoteBase)
}

// assertListAborted 检查列举失败时整次作废：不传任何文件，返回 ErrListFailed，并指出是哪个目录。
func assertListAborted(t *testing.T, fx *fixture, st *Stats, err error, dir string) {
	t.Helper()
	if !errors.Is(err, ErrListFailed) {
		t.Fatalf("应该返回 ErrListFailed，得到 %v", err)
	}
	if !strings.Contains(err.Error(), dir) {
		t.Errorf("错误里应该指出失败的目录 %s: %v", dir, err)
	}
	if len(fx.be.uploads) != 0 || len(fx.be.mkdirs) != 0 {
		t.Errorf("列举失败时不应该上传任何文件: %v %v", fx.be.uploads, fx.be.mkdirs)
	}
	if st == nil || st.Uploaded != 0 {
		t.Errorf("结算: %+v", st)
	}
}

func TestRun_UploadRateLimitIsReported(t *testing.T) {
	shortBackoff(t)
	for _, tc := range []struct {
		name    string
		prepare func(fx *fixture)
		want    []string
		failed  int // 计入失败的文件数
	}{
		{
			name: "没有被限流",
			want: nil,
		},
		{
			name: "上传",
			prepare: func(fx *fixture) {
				fx.be.errs["/apps/cdsync/a.txt"] = []error{rateLimited()}
				fx.be.errs["/apps/cdsync/sub/b.txt"] = []error{rateLimited()}
			},
			want: []string{"上传 a.txt，暂停 0.0 秒后重试", "上传 sub/b.txt，暂停 0.0 秒后重试"},
		},
		{
			name: "为上传确认目录",
			prepare: func(fx *fixture) {
				fx.be.mkdirErrs["/apps/cdsync/sub"] = []error{rateLimited()}
			},
			want: []string{"上传 sub/b.txt，暂停 0.0 秒后重试"},
		},
		{
			name: "重试次数用尽",
			prepare: func(fx *fixture) {
				fx.be.errs["/apps/cdsync/a.txt"] = []error{rateLimited(), rateLimited(), rateLimited(), rateLimited(), rateLimited(), rateLimited()}
			},
			// 最后一次失败不输出限流行，只按现有方式计入失败。
			want: []string{
				"上传 a.txt，暂停 0.0 秒后重试", "上传 a.txt，暂停 0.0 秒后重试", "上传 a.txt，暂停 0.0 秒后重试",
				"上传 a.txt，暂停 0.0 秒后重试", "上传 a.txt，暂停 0.0 秒后重试",
			},
			failed: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newFixture(t, map[string]string{"a.txt": "a", "sub/b.txt": "b"})
			if tc.prepare != nil {
				tc.prepare(fx)
			}
			var out strings.Builder
			if st := fx.mustRun(t, Options{Transfers: 2, Out: &out}); st.Failed != int64(tc.failed) {
				t.Errorf("失败的文件数 = %d, want %d: %+v", st.Failed, tc.failed, st)
			}
			if got := rateLimitLines(t, out.String()); !slices.Equal(got, tc.want) {
				t.Errorf("限流行 = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRun_RateLimitSummarySeparatesCompareAndUpload(t *testing.T) {
	const backoff = 100 * time.Millisecond
	setBackoff(t, backoff)
	// 先让目标上有了 sub，应用目录才会被列举，并且它要列一次。
	fx := newFixture(t, map[string]string{"a.txt": "a", "sub/b.txt": "b"})
	fx.mustRun(t, Options{})
	fx.resetCalls()
	fx.be.listErrs[remoteBase] = []error{rateLimited()}
	fx.be.remove("/apps/cdsync/a.txt")
	fx.be.errs["/apps/cdsync/a.txt"] = []error{rateLimited(), rateLimited()}

	st := fx.mustRun(t, Options{Transfers: 1})
	if st.RateLimits == nil {
		t.Fatalf("被限流过，应该给出限流汇总: %+v", st)
	}
	if st.RateLimits.Compare.Count != 1 || st.RateLimits.Upload.Count != 2 {
		t.Errorf("次数 = %+v, want 比对 1 次、上传 2 次", *st.RateLimits)
	}
	compare, upload := st.RateLimits.Compare.Wait, st.RateLimits.Upload.Wait
	// 比对只暂停了一次，至少等了一个暂停时长；上传暂停了两次，第二次翻倍，等得比比对的两倍还久。
	if compare < backoff {
		t.Errorf("比对的等待 %v 不到一个暂停时长 %v", compare, backoff)
	}
	if upload <= 2*compare {
		t.Errorf("上传的等待 %v 该明显多于比对 %v 的两倍", upload, compare)
	}
}

func TestRun_RateLimitSummaryOmitted(t *testing.T) {
	shortBackoff(t)

	t.Run("没有被限流", func(t *testing.T) {
		fx := newFixture(t, map[string]string{"a.txt": "a"})
		if st := fx.mustRun(t, Options{}); st.RateLimits != nil {
			t.Errorf("没有被限流，不该给出限流汇总: %+v", st.RateLimits)
		}
	})

	t.Run("被中断", func(t *testing.T) {
		fx := newFixture(t, map[string]string{"a.txt": "a", "b.txt": "b"})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		fx.be.errs["/apps/cdsync/a.txt"] = []error{rateLimited()}
		fx.be.hook = func(string) { cancel() }

		st, _ := Run(ctx, fx.be, fx.src, remoteBase, Options{Transfers: 1, Out: &strings.Builder{}})
		if st.RateLimits != nil {
			t.Errorf("中断的运行没有跑完，不该给出限流汇总: %+v", st.RateLimits)
		}
	})
}

// 同一段暂停里被拒的请求再多，等待时长也只计一次。
func TestGate_PauseCountsSharedPauseOnce(t *testing.T) {
	g := &gate{}
	g.pause(compareReq, 5*time.Second)
	g.pause(compareReq, 5*time.Second)
	g.pause(uploadReq, 5*time.Second)
	limits := g.limited()
	if limits.Compare.Wait < 5*time.Second || limits.Compare.Wait >= 2*5*time.Second {
		t.Errorf("比对的等待 %v 该是一个暂停时长，不随被拒的请求数累加", limits.Compare.Wait)
	}
	if limits.Compare.Count != 2 || limits.Upload.Count != 1 {
		t.Errorf("次数 = %+v, want 比对 2 次、上传 1 次", *limits)
	}
}

func TestRateLimits_Line(t *testing.T) {
	for _, tc := range []struct {
		limits RateLimits
		want   string
	}{
		{RateLimits{Compare: RateLimitTally{Count: 3, Wait: 35 * time.Second}, Upload: RateLimitTally{Count: 5, Wait: 155 * time.Second}},
			"限流: 比对 3 次（等待 35 秒），上传 5 次（等待 2 分 35 秒）"},
		{RateLimits{Upload: RateLimitTally{Count: 1, Wait: 10 * time.Second}}, "限流: 上传 1 次（等待 10 秒）"},
		{RateLimits{Compare: RateLimitTally{Count: 2, Wait: 15 * time.Second}}, "限流: 比对 2 次（等待 15 秒）"},
	} {
		if got := tc.limits.Line(); got != tc.want {
			t.Errorf("Line() = %q, want %q", got, tc.want)
		}
	}
}

func TestRun_FileModifiedDuringUploadIsUploadedAgainNextTime(t *testing.T) {
	fx := newFixture(t, map[string]string{"a.txt": "v1"})
	fx.be.hook = func(string) {
		write(t, filepath.Join(fx.src, "a.txt"), "v2", time.Unix(1_900_000_000, 0))
	}
	if st := fx.mustRun(t, Options{Transfers: 1}); st.Uploaded != 1 || st.Failed != 0 {
		t.Fatalf("上传本身是成功的: %+v", st)
	}
	// 目标上记的是上传前的修改时间，和源对不上，下次会重传。
	if st := fx.mustRun(t, Options{}); st.Uploaded != 1 || st.Unchanged != 0 {
		t.Errorf("复制期间被修改的文件下次应该重传: %+v", st)
	}
}

func TestRun_DryRunChangesNothing(t *testing.T) {
	fx := newFixture(t, map[string]string{"a.txt": "a"})
	var out strings.Builder
	// dry-run 也先比对目标，只是不真的上传。
	st, err := fx.run(t, Options{DryRun: true, Out: &out})
	if err != nil {
		t.Fatal(err)
	}
	if st.Planned != 1 || st.Uploaded != 0 || len(fx.be.uploads) != 0 {
		t.Fatalf("%+v", st)
	}
	if !strings.Contains(out.String(), "DRY-RUN: 将上传 a.txt") || strings.Contains(out.String(), "正在比对") {
		t.Errorf("dry-run 输出 = %q", out.String())
	}

	fx.mustRun(t, Options{})
	st, err = fx.run(t, Options{DryRun: true, Out: &out})
	if err != nil || st.Planned != 0 || st.Unchanged != 1 {
		t.Errorf("目标上已有的文件不该出现在 dry-run 里: %+v, %v", st, err)
	}
}

func TestRun_InterruptedKeepsCompletedProgress(t *testing.T) {
	fx := newFixture(t, map[string]string{"a.txt": "a", "b.txt": "b", "c.txt": "c"})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	fx.be.hook = func(string) { cancel() }

	st, err := Run(ctx, fx.be, fx.src, remoteBase, Options{Transfers: 1, Out: &strings.Builder{}})
	if err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if st.Uploaded != 1 || st.Failed != 0 {
		t.Fatalf("中断后不该再开始新的上传: %+v", st)
	}
	if len(fx.be.uploads) != 1 {
		t.Errorf("中断后不该再开始新的上传，上传了 %v", fx.be.uploads)
	}
	if _, ok := fx.be.get("/apps/cdsync/a.txt"); !ok {
		t.Error("中断前已成功的文件应该在目标上")
	}
	if st.Timing != nil {
		t.Error("中断的运行没有跑完，不该给出耗时")
	}
}

func TestRun_InterruptedListingUploadsNothing(t *testing.T) {
	fx := newFixture(t, map[string]string{"a.txt": "a", "sub/b.txt": "b", "sub/c.txt": "c"})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	fx.be.listHook = func(string) { cancel() }

	st, err := Run(ctx, fx.be, fx.src, remoteBase, Options{Transfers: 1, Out: &strings.Builder{}})
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrListFailed) || st.Uploaded != 0 || len(fx.be.uploads) != 0 {
		t.Errorf("列举被中断: err=%v, %+v, 上传 %v", err, st, fx.be.uploads)
	}
	if got := strings.Join(fx.be.lists, ","); got != remoteBase {
		t.Errorf("中断后不该继续列举: %s", got)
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
	filter, err := NewFilter([]string{"*.txt"}, []string{"cache/"}, "")
	if err != nil {
		t.Fatal(err)
	}

	st := fx.mustRun(t, Options{Filter: filter})
	// 符号链接、cache 目录（整棵算一个）、photo.jpg、notes.md
	if st.Uploaded != 1 || st.Filtered != 4 {
		t.Fatalf("%+v", st)
	}
	if got := fx.be.uploads[0]; got != "/apps/cdsync/a.txt" {
		t.Errorf("上传的是 %s", got)
	}
	// 被过滤的目录、没有文件要传的目录都不去列举。
	if got := strings.Join(fx.be.lists, ","); got != remoteBase {
		t.Errorf("列举的目标目录: %s", got)
	}
}

func TestRun_SizeRuleFiltersFilesAndSkipsTheirDirectories(t *testing.T) {
	fx := newFixture(t, map[string]string{
		"five.txt": "12345", "six.txt": "123456", "big/other.bin": "0123456789",
	})
	filter, err := NewFilter(nil, nil, "5B")
	if err != nil {
		t.Fatal(err)
	}

	st := fx.mustRun(t, Options{Filter: filter})
	// 等于阈值的传，超过的被过滤；被过滤是用户的要求，不算失败。
	if st.Uploaded != 1 || st.Failed != 0 || st.Unchanged != 0 || st.Filtered != 2 || st.FilteredBySize != 2 {
		t.Fatalf("%+v", st)
	}
	if got := fx.be.uploads[0]; got != "/apps/cdsync/five.txt" {
		t.Errorf("上传的是 %s", got)
	}
	// big/ 里只有超过阈值的文件，不用去问网盘。
	if got := strings.Join(fx.be.lists, ","); got != remoteBase {
		t.Errorf("列举的目标目录: %s", got)
	}
}

func TestRun_EmptyDirectoriesAreNotListed(t *testing.T) {
	fx := newFixture(t, map[string]string{"a.txt": "a"})
	if err := os.MkdirAll(filepath.Join(fx.src, "empty", "deeper"), 0o700); err != nil {
		t.Fatal(err)
	}
	fx.mustRun(t, Options{})
	if got := strings.Join(fx.be.lists, ","); got != remoteBase {
		t.Errorf("列举的目标目录: %s", got)
	}
}

func TestRun_UnreadableDirectoryIsAFailureAndIsNotListed(t *testing.T) {
	fx := newFixture(t, map[string]string{"a.txt": "a", "locked/b.txt": "b"})
	fx.mustRun(t, Options{})
	// 让 locked 目录读不了：算一个失败，b.txt 无从比对，也不用去问网盘。
	os.Chmod(filepath.Join(fx.src, "locked"), 0o000)
	t.Cleanup(func() { os.Chmod(filepath.Join(fx.src, "locked"), 0o700) })
	if os.Geteuid() == 0 {
		t.Skip("root 可以读取任何目录")
	}

	fx.resetCalls()
	st := fx.mustRun(t, Options{})
	if st.Failed == 0 || st.Uploaded != 0 {
		t.Fatalf("读不了的目录应该算作失败: %+v", st)
	}
	if got := strings.Join(fx.be.lists, ","); got != remoteBase {
		t.Errorf("列举的目标目录: %s", got)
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
	go reportProgress(stop, finished, &display{out: &out, live: true}, &total, c, &listing{}, new(uploadClock))
	close(stop)
	<-finished
	got := out.String()
	// 运行再快、一次 tick 都没等到，也要有结算行，并且把之前的进度行擦掉。
	if !strings.HasPrefix(got, "传输中: 10 B / 10 B") || !strings.Contains(got, "\x1b[1A\r\x1b[J已传输: 10 B / 10 B，已上传 1 个，失败 0，跳过 0，用时 0.0 秒，速度 ") || !strings.HasSuffix(got, "\n") {
		t.Errorf("进度输出 = %q", got)
	}
}

func TestReportProgress_ListingLine(t *testing.T) {
	var out strings.Builder
	var total atomic.Int64
	ls := &listing{}
	ls.active.Store(true)
	ls.total.Store(3)
	ls.done.Store(1)
	c := &counter{}

	// 终端里只有一行“正在比对目标”；列举没完成就结束，不留结算行。
	stop, finished := make(chan struct{}), make(chan struct{})
	go reportProgress(stop, finished, &display{out: &out, live: true}, &total, c, ls, new(uploadClock))
	close(stop)
	<-finished
	if got := out.String(); got != "正在比对目标: 已比对 1 / 共 3 个目录\n\x1b[1A\r\x1b[J" {
		t.Errorf("终端输出 = %q", got)
	}

	// 不是终端：什么都不显示。
	out.Reset()
	stop, finished = make(chan struct{}), make(chan struct{})
	go reportProgress(stop, finished, &display{out: &out}, &total, c, ls, new(uploadClock))
	close(stop)
	<-finished
	if got := out.String(); got != "" {
		t.Errorf("非终端输出 = %q", got)
	}
}

// transferSeconds 返回输出里传输行的用时，单位是秒。数值只用来比较相对关系。
func transferSeconds(t *testing.T, out string) float64 {
	t.Helper()
	var line string
	for l := range strings.SplitSeq(out, "\n") {
		if strings.HasPrefix(l, "已传输: ") {
			line = l
		}
	}
	_, use, ok := strings.Cut(line, "，用时 ")
	sec, _, _ := strings.Cut(use, " 秒，")
	elapsed, err := strconv.ParseFloat(sec, 64)
	if !ok || err != nil {
		t.Fatalf("传输行里读不出用时: %q\n%s", line, out)
	}
	return elapsed
}

func TestRun_TransferLineTimesOnlyUpload(t *testing.T) {
	t.Run("不含扫描源和比对目标", func(t *testing.T) {
		// 列举目标花去 200 毫秒，上传本身几乎不花时间：传输行的用时因此不到整次运行的一半。
		fx := newFixture(t, map[string]string{"a.txt": "a"})
		fx.be.listHook = func(string) { time.Sleep(200 * time.Millisecond) }
		var out strings.Builder
		start := time.Now()
		fx.mustRun(t, Options{Out: &out})
		elapsed := transferSeconds(t, out.String())
		if ran := time.Since(start).Seconds(); elapsed >= ran/2 {
			t.Errorf("传输行的用时 %.1f 秒不该包含比对目标，整次运行 %.1f 秒:\n%s", elapsed, ran, out.String())
		}
	})

	t.Run("包含因限流而暂停的时间", func(t *testing.T) {
		// 上传被限流一次、暂停 100 毫秒：传输行的用时不少于暂停的时长。
		setBackoff(t, 100*time.Millisecond)
		fx := newFixture(t, map[string]string{"a.txt": "a"})
		fx.be.errs["/apps/cdsync/a.txt"] = []error{rateLimited()}
		var out strings.Builder
		if st := fx.mustRun(t, Options{Transfers: 1, Out: &out}); st.Uploaded != 1 {
			t.Fatalf("%+v", st)
		}
		if elapsed := transferSeconds(t, out.String()); elapsed < 0.1 {
			t.Errorf("传输行的用时 %.1f 秒不该扣掉限流的暂停:\n%s", elapsed, out.String())
		}
	})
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
	go reportProgress(stop, finished, &display{out: &out, live: true}, &total, c, &listing{}, new(uploadClock))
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

func TestDisplay_LiveKeepsRateLimitLinesAndPinsProgress(t *testing.T) {
	var out strings.Builder
	d := &display{out: &out, live: true}
	d.redraw = func() { d.draw("进度 1", "  正在复制 a") }
	d.refresh()

	// 终端里限流行留在屏幕上，进度区让位后画到它下面。
	d.note(rateLimitLine("比对", "docs", 5*time.Second))
	if got, want := out.String(), "进度 1\n  正在复制 a\n\x1b[2A\r\x1b[J限流: 比对 docs，暂停 5 秒后重试\n进度 1\n  正在复制 a\n"; got != want {
		t.Errorf("终端输出 = %q, want %q", got, want)
	}

	// 不是终端：按先后顺序直接写出。
	out.Reset()
	(&display{out: &out}).note(rateLimitLine("上传", "photos/a.jpg", 10*time.Second))
	if got, want := out.String(), "限流: 上传 photos/a.jpg，暂停 10 秒后重试\n"; got != want {
		t.Errorf("非终端输出 = %q, want %q", got, want)
	}
}

func TestDisplay_LiveListingHintSurvivesRateLimitLine(t *testing.T) {
	// dry-run 没有进度协程，列举期间的提示也要在限流行之后重画，列完再擦掉。
	var out strings.Builder
	d := &display{out: &out, live: true}
	d.showListing("正在比对目标")
	d.note(rateLimitLine("比对", ".", 5*time.Second))
	d.hideListing()
	want := "正在比对目标\n\x1b[1A\r\x1b[J限流: 比对 .，暂停 5 秒后重试\n正在比对目标\n\x1b[1A\r\x1b[J"
	if got := out.String(); got != want {
		t.Errorf("终端输出 = %q, want %q", got, want)
	}
}

func TestFormatPause(t *testing.T) {
	// 暂停时长都是整秒，整秒不带小数；不足一分钟的才这样写。
	for in, want := range map[time.Duration]string{
		5 * time.Second:         "5 秒",
		40 * time.Second:        "40 秒",
		80 * time.Second:        "1 分 20 秒",
		1500 * time.Millisecond: "1.5 秒",
	} {
		if got := formatPause(in); got != want {
			t.Errorf("formatPause(%v) = %q, want %q", in, got, want)
		}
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
	// Out 不是终端：每个文件一行，最后留一行结算，没有就地刷新的进度行，也没有列举目标的行。
	fx.mustRun(t, Options{Out: &out})
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "a.txt  1 B  用时 ") || !strings.HasPrefix(lines[1], "sub/b.txt  1 B  用时 ") ||
		!strings.HasPrefix(lines[2], "已传输: 2 B / 2 B，已上传 2 个，失败 0，跳过 0") {
		t.Errorf("输出到非终端时每个文件一行加一行结算，得到 %q", lines)
	}

	// dry-run 逐个打印文件名，不夹进度行。
	out.Reset()
	fx.mustRun(t, Options{DryRun: true, Out: &out})
	if strings.Contains(out.String(), "传输") {
		t.Errorf("dry-run 不应该有进度行: %q", out.String())
	}
}

// blockingBackend 让每次 List 进入后停在 release 上，用来观测列举的并发峰值。
type blockingBackend struct {
	mu      sync.Mutex
	cur     int
	peak    int
	want    int
	reached chan struct{}
	once    sync.Once
	release chan struct{}
	subdirs map[string]bool
}

func newBlockingBackend(want int, subdirs map[string]bool) *blockingBackend {
	return &blockingBackend{want: want, reached: make(chan struct{}), release: make(chan struct{}), subdirs: subdirs}
}

func (b *blockingBackend) MkdirAll(context.Context, string) error       { return nil }
func (b *blockingBackend) Upload(context.Context, string, string) error { return nil }

func (b *blockingBackend) List(ctx context.Context, dir string) (map[string]backend.File, map[string]bool, error) {
	b.mu.Lock()
	b.cur++
	if b.cur > b.peak {
		b.peak = b.cur
	}
	if b.cur >= b.want {
		b.once.Do(func() { close(b.reached) })
	}
	b.mu.Unlock()

	// 第一层只有应用目录，放行它，才能在第二层观测到并发。
	if dir != remoteBase {
		select {
		case <-b.release:
		case <-ctx.Done():
		}
	}

	b.mu.Lock()
	b.cur--
	b.mu.Unlock()
	if dir == remoteBase {
		return nil, b.subdirs, nil
	}
	return nil, nil, nil
}

func (b *blockingBackend) peakValue() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.peak
}

func TestRun_CheckersLimitsListingConcurrency(t *testing.T) {
	const count = 6
	src := t.TempDir()
	subdirs := map[string]bool{}
	for i := range count {
		name := fmt.Sprintf("d%d/f.txt", i)
		write(t, filepath.Join(src, filepath.FromSlash(name)), "x", time.Unix(1_700_000_000, 0))
		subdirs[fmt.Sprintf("d%d", i)] = true
	}

	for _, tc := range []struct {
		name     string
		checkers int
		want     int
		dryRun   bool
	}{
		{"两个检查器", 2, 2, false},
		{"八个检查器", 8, count, false},
		{"dry-run 也受检查器限制", 3, 3, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			be := newBlockingBackend(tc.want, subdirs)
			ctx := t.Context()
			done := make(chan error, 1)
			go func() {
				_, err := Run(ctx, be, src, remoteBase, Options{Checkers: tc.checkers, DryRun: tc.dryRun, Out: new(strings.Builder)})
				done <- err
			}()
			select {
			case <-be.reached:
			case <-time.After(5 * time.Second):
				t.Fatal("没有达到预期的列举并发数")
			}
			if got := be.peakValue(); got != tc.want {
				t.Errorf("列举并发峰值 = %d, want %d", got, tc.want)
			}
			close(be.release)
			if err := <-done; err != nil {
				t.Fatalf("Run: %v", err)
			}
		})
	}
}
