package copier

import (
	"strings"
	"testing"
)

func newFilter(t *testing.T, include, exclude []string) *Filter {
	t.Helper()
	f, err := NewFilter(include, exclude, "")
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// 例子取自 https://rclone.org/filtering/ 的 Pattern syntax 与 Filter pattern examples。
func TestFilter_File(t *testing.T) {
	cases := []struct {
		include, exclude []string
		matches, others  []string
	}{
		{
			exclude: []string{"*.jpg"},
			matches: []string{"file.png", "dir/file.png"},
			others:  []string{"file.jpg", "dir/file.jpg"},
		},
		{
			exclude: []string{"/*.jpg"},
			matches: []string{"dir/file.jpg", "file.png"},
			others:  []string{"file.jpg"},
		},
		{
			exclude: []string{"*.{jpg,png}"},
			matches: []string{"file.gif", "dir/file.gif"},
			others:  []string{"file.jpg", "dir/file.png"},
		},
		{
			exclude: []string{"dir/**"},
			matches: []string{"file.png", "subdir/file.png"},
			others:  []string{"dir/anyfile", "subdir/dir/subsub/anyfile"},
		},
		{
			exclude: []string{"*.t?t"},
			matches: []string{"file.png", "file.qxt"},
			others:  []string{"file.txt", "file.tzt", "dir/file.tzt"},
		},
		{
			exclude: []string{"*.[a-z]"},
			matches: []string{"file.0", "dir/file.1"},
			others:  []string{"file.a", "dir/file.b"},
		},
		{
			exclude: []string{`*\.\d\d\d`},
			matches: []string{"file.abc", "dir/file.def"},
			others:  []string{"file.012", "dir/file.345"},
		},
		{
			exclude: []string{`*.{{jpe?g}}`}, // 内嵌正则
			matches: []string{"file.png", "dir/file.jpeeg"},
			others:  []string{"file.jpeg", "dir/file.jpg"},
		},
		{
			exclude: []string{"file.jpg"}, // 匹配路径末尾的完整一段
			matches: []string{"afile.jpg", "directory/afile.jpg"},
			others:  []string{"file.jpg", "directory/file.jpg"},
		},
		{
			exclude: []string{"*.jpg"}, // 大小写敏感
			matches: []string{"photo.JPG", "dir/photo.JPG"},
		},
		{
			// 先检查 include：被 include 匹配的文件不再受 exclude 影响；
			// exclude 只对没被 include 匹配的文件起作用
			include: []string{"*.jpg"},
			exclude: []string{"dir/*"},
			matches: []string{"file.jpg", "sub/file.jpg", "dir/a.jpg"},
			others:  []string{"dir/file.png", "file.png"},
		},
		{
			// 同类规则从左到右；给了 include 就隐含排除其余一切
			include: []string{"*.jpg", "*.png"},
			matches: []string{"a.jpg", "x/a.png"},
			others:  []string{"a.gif", "photo.JPG"},
		},
		{
			exclude: []string{"dir1/**", "dir2/*"}, // 多条 exclude 并存
			matches: []string{"other/a", "dir2/sub/a"},
			others:  []string{"dir1/deep/a", "dir2/a"},
		},
		{
			// 排除的目录规则先于 include 生效：被排除的目录连同里面的文件一起出局。
			// rclone 原样做会复制 secrets/backup.jpg（见 ADR 0005）。
			include: []string{"*.jpg"},
			exclude: []string{"secrets/"},
			matches: []string{"a.jpg", "photos/a.jpg"},
			others:  []string{"secrets/backup.jpg", "secrets/deep/backup.jpg", "x/secrets/backup.jpg"},
		},
	}
	for _, c := range cases {
		f := newFilter(t, c.include, c.exclude)
		for _, p := range c.matches {
			if !f.File(p) {
				t.Errorf("include=%v exclude=%v: %q 应该参与复制", c.include, c.exclude, p)
			}
		}
		for _, p := range c.others {
			if f.File(p) {
				t.Errorf("include=%v exclude=%v: %q 不应该参与复制", c.include, c.exclude, p)
			}
		}
	}
}

func TestFilter_EmptyPassesEverything(t *testing.T) {
	var nilFilter *Filter
	for _, f := range []*Filter{nilFilter, newFilter(t, nil, nil)} {
		if !f.File("x.tmp") || !f.Dir("node_modules") || !f.Dir("a/b") {
			t.Errorf("%v: 没有规则时应该放行一切", f)
		}
	}
}

func TestFilter_Dir(t *testing.T) {
	cases := []struct {
		include, exclude []string
		enter, skip      []string
	}{
		{
			exclude: []string{"cache/"},
			enter:   []string{"src", "cachex", "src/cache-other"},
			skip:    []string{"cache", "a/cache"},
		},
		{
			exclude: []string{"/cache/"}, // 以 / 开头只匹配顶层
			enter:   []string{"src", "a/cache"},
			skip:    []string{"cache"},
		},
		{
			// 不以 / 开头的 include 可能出现在任何目录里，所以每个目录都要进
			include: []string{"*.jpg"},
			enter:   []string{"a", "a/b", "photos"},
		},
		{
			include: []string{"/*.jpg"}, // 只有顶层文件匹配，子目录都不用进
			skip:    []string{"a", "a/b"},
		},
		{
			// 只有 a 的直接子文件匹配，a 的子目录都不用进
			include: []string{"/a/*.jpg"},
			enter:   []string{"a"},
			skip:    []string{"a/b", "b", "c/d"},
		},
		{
			// 目录规则只决定是否进入这个目录本身；子目录和文件都要靠别的规则
			include: []string{"/directory/"},
			enter:   []string{"directory"},
			skip:    []string{"directory/sub", "other"},
		},
		{
			// 目录规则对其子目录同样生效，所以 a/cache 也不进
			include: []string{"*.jpg"},
			exclude: []string{"cache/", "node_modules/"},
			enter:   []string{"a", "a/cachex"},
			skip:    []string{"cache", "a/cache", "node_modules"},
		},
		{
			// 文档里的例子：dir1、dir2 整个不进，其余目录都进
			include: []string{"*.pdf"},
			exclude: []string{"/dir1/", "/dir2/"},
			enter:   []string{"x/dir1x", "sub"},
			skip:    []string{"dir1", "dir2", "dir1/inner"},
		},
		{
			// 含 ** 的规则同时也是目录规则，excl 整个不进；里面的文件本来也不会复制
			exclude: []string{"/excl/**"},
			skip:    []string{"excl", "excl/sub"},
		},
	}
	for _, c := range cases {
		f := newFilter(t, c.include, c.exclude)
		for _, d := range c.enter {
			if !f.Dir(d) {
				t.Errorf("include=%v exclude=%v: 应该进入目录 %q", c.include, c.exclude, d)
			}
		}
		for _, d := range c.skip {
			if f.Dir(d) {
				t.Errorf("include=%v exclude=%v: 不应该进入目录 %q", c.include, c.exclude, d)
			}
		}
	}
}

// 被裁剪的目录里不能有会被复制的文件，否则裁剪会改变结果。
func TestFilter_PrunedDirsHoldNoIncludedFiles(t *testing.T) {
	for _, c := range []struct{ include, exclude []string }{
		{include: []string{"/*.jpg"}},
		{include: []string{"/a/*.jpg"}},
		{include: []string{"/directory/"}},
		{include: []string{"*.jpg"}, exclude: []string{"cache/", "node_modules/"}},
		{include: []string{"*.pdf"}, exclude: []string{"/dir1/", "/dir2/"}},
		{include: []string{"*.jpg"}, exclude: []string{"secret/**"}},
	} {
		f := newFilter(t, c.include, c.exclude)
		for _, file := range []string{
			"a/x.jpg", "a/b/x.jpg", "a/b/c/x.jpg", "b/x.jpg", "cache/x.jpg", "cache/deep/x.jpg",
			"node_modules/x.jpg", "secret/x.jpg", "secret/deep/x.jpg", "x.jpg", "x/y/z.jpg", "a.jpg",
		} {
			if dir, _, _ := strings.Cut(file, "/"); dir != file && f.File(file) && !f.Dir(dir) {
				t.Errorf("include=%v exclude=%v: %q 会被复制，但目录 %q 不会被遍历", c.include, c.exclude, file, dir)
			}
		}
	}
}

func TestFilter_InvalidPattern(t *testing.T) {
	for _, c := range []struct{ include, exclude []string }{
		{include: []string{"a["}},
		{exclude: []string{"a{b"}},
		{exclude: []string{"\\"}},
		{exclude: []string{""}},
		{exclude: []string{"/"}},
		{exclude: []string{"***"}},       // rclone 拒绝连续三个星号
		{exclude: []string{`{{*.txt}}`}}, // 内嵌正则里 * 前面没有东西
		{exclude: []string{`\q`}},        // 不是正则的转义
	} {
		if _, err := NewFilter(c.include, c.exclude, ""); err == nil {
			t.Errorf("include=%v exclude=%v: 非法规则应该报错", c.include, c.exclude)
		}
	}
}

// 报错说明是中文的，带上选项名和规则本身。
func TestFilter_InvalidPatternMessage(t *testing.T) {
	for _, c := range []struct {
		include, exclude []string
		want             string
	}{
		{include: []string{"*.jpg", "a["}, want: `--include 的规则 "a[" 无效`},
		{exclude: []string{"a{b"}, want: `--exclude 的规则 "a{b" 无效`},
		{exclude: []string{"\\"}, want: `--exclude 的规则 "\\" 无效: 反斜杠后面没有字符`},
	} {
		_, err := NewFilter(c.include, c.exclude, "")
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("include=%v exclude=%v: 报错应该包含 %q，实际是 %v", c.include, c.exclude, c.want, err)
		}
	}
}

// rclone 推不出目录规则的 include（花括号里有 /、或内嵌正则）会退化成遍历所有目录，
// 文件照样按规则匹配。
func TestFilter_BracesAndRegexp(t *testing.T) {
	f := newFilter(t, []string{`{{.*\.jpg}}`, "{a,b}/*.png"}, nil)
	for _, p := range []string{"x.jpg", "deep/x.jpg", "a/y.png", "b/y.png"} {
		if !f.File(p) {
			t.Errorf("%q 应该参与复制", p)
		}
	}
	for _, p := range []string{"x.png", "c/y.png", "a/x.gif", "b/deep/y.png"} {
		if f.File(p) {
			t.Errorf("%q 不应该参与复制", p)
		}
	}
	for _, d := range []string{"a", "a/c", "photos", "c/d/e"} {
		if !f.Dir(d) {
			t.Errorf("应该进入目录 %q", d)
		}
	}
}

// 大小规则沿用 rclone 的 SizeSuffix：裸数字按 KiB，等于阈值仍复制，off 表示不限。
func TestFilter_SizeFits(t *testing.T) {
	cases := []struct {
		max  string
		size int64
		want bool
	}{
		{"", 1 << 40, true},         // 没给 --max-size
		{"off", 1 << 40, true},      // 显式不限
		{"1G", 1 << 30, true},       // 等于阈值
		{"1G", 1<<30 + 1, false},    // 超过一字节
		{"1g", 1 << 30, true},       // 后缀不分大小写
		{"100", 100 << 10, true},    // 裸数字按 KiB
		{"100", 100<<10 + 1, false}, // 裸数字按 KiB
		{"1KiB", 1024, true},        // 显式的二进制单位
		{"1.5M", 1536 << 10, true},  // 允许小数
		{"0", 0, true},              // 0 是有效阈值：只复制空文件
		{"0", 1, false},
	}
	for _, c := range cases {
		f, err := NewFilter(nil, nil, c.max)
		if err != nil {
			t.Fatalf("--max-size %q: %v", c.max, err)
		}
		if got := f.SizeFits(c.size); got != c.want {
			t.Errorf("--max-size %q, size %d: SizeFits = %v, want %v", c.max, c.size, got, c.want)
		}
	}
	// nil Filter 等价于没有规则。
	var nilFilter *Filter
	if !nilFilter.SizeFits(1 << 40) {
		t.Error("nil Filter 应该放行一切")
	}
}

func TestFilter_InvalidMaxSize(t *testing.T) {
	for _, max := range []string{"1X", "abc", "-1", "1MB"} {
		_, err := NewFilter(nil, nil, max)
		if err == nil {
			t.Errorf("--max-size %q 应该报错", max)
			continue
		}
		if want := `--max-size 的值 "` + max + `" 无效`; !strings.Contains(err.Error(), want) {
			t.Errorf("--max-size %q: 报错应该包含 %q，实际是 %v", max, want, err)
		}
	}
}
