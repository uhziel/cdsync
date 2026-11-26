package copier

import (
	"strings"
	"testing"
)

func newFilter(t *testing.T, include, exclude []string) *Filter {
	t.Helper()
	f, err := NewFilter(include, exclude)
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
			include: []string{"/a/*.jpg"},
			enter:   []string{"a", "a/b"},
			skip:    []string{"b", "c/d"},
		},
		{
			// 目录规则本身不包含文件，只用来决定进入哪些目录
			include: []string{"/directory/"},
			enter:   []string{"directory", "directory/sub"},
			skip:    []string{"other"},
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
			// 只排除、不包含时不裁剪目录；其中的文件由文件规则决定
			exclude: []string{"/excl/**"},
			enter:   []string{"excl", "excl/sub"},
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
	} {
		f := newFilter(t, c.include, c.exclude)
		for _, file := range []string{"a/x.jpg", "a/b/x.jpg", "b/x.jpg", "cache/x.jpg", "node_modules/x.jpg", "x.jpg", "a.jpg"} {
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
	} {
		if _, err := NewFilter(c.include, c.exclude); err == nil {
			t.Errorf("include=%v exclude=%v: 非法规则应该报错", c.include, c.exclude)
		}
	}
}
