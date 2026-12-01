package copier

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/filter"
)

// Filter 按 rclone 的规则决定哪些路径参与复制。
//
// 规则交给 rclone 解析和匹配，cdsync 只固定它们的顺序（见 ADR 0005）：
// 排除的目录规则、全部包含规则、其余排除规则，最后在给了包含规则时补一条
// “排除一切”。首个匹配的规则生效。排除的目录规则排在最前，是为了让被排除的
// 目录连同里面的文件一起出局，哪怕其中的文件能被包含规则匹配上。
type Filter struct {
	f   *filter.Filter
	dir func(string) (bool, error)
}

// NewFilter 解析包含与排除规则。两者都为空时放行一切。
func NewFilter(include, exclude []string) (*Filter, error) {
	// rclone 的日志走它自己的 logger，而 copy 的输出只能有 cdsync 自己的文本。
	fs.SetLogger(slog.NewTextHandler(io.Discard, nil))
	// nil 表示 rclone 的默认选项：区分大小写，不按大小和时间过滤。
	f, err := filter.NewFilter(nil)
	if err != nil {
		return nil, err
	}
	add := func(patterns []string, include bool, flag string) error {
		for _, pattern := range patterns {
			// rclone 把空规则当成不匹配任何东西，把 "/" 当成排除一切，都是静默的。
			if pattern == "" || pattern == "/" {
				return fmt.Errorf("%s 的规则 %q 无效: 规则不能为空", flag, pattern)
			}
			// 结尾落单的反斜杠会被 rclone 当成转义行尾的 $，也是静默接受。
			if danglingBackslash(pattern) {
				return fmt.Errorf("%s 的规则 %q 无效: 反斜杠后面没有字符", flag, pattern)
			}
			if err := f.Add(include, pattern); err != nil {
				return fmt.Errorf("%s 的规则 %q 无效: %w", flag, pattern, err)
			}
		}
		return nil
	}
	var dirs, files []string
	for _, p := range exclude {
		if strings.HasSuffix(p, "/") {
			dirs = append(dirs, p)
		} else {
			files = append(files, p)
		}
	}
	if err := add(dirs, false, "--exclude"); err != nil {
		return nil, err
	}
	if err := add(include, true, "--include"); err != nil {
		return nil, err
	}
	if err := add(files, false, "--exclude"); err != nil {
		return nil, err
	}
	if len(include) > 0 {
		// 与 rclone 的 --include 一样，隐含一条“排除一切”。
		if err := f.Add(false, "/**"); err != nil {
			return nil, err
		}
	}
	return &Filter{
		f:   f,
		dir: f.IncludeDirectory(context.Background(), nil), // 没有 --exclude-if-present，不需要列出目录内容
	}, nil
}

// danglingBackslash 报告规则结尾是否有落单的反斜杠。成对的反斜杠表示一个字面的反斜杠。
func danglingBackslash(pattern string) bool {
	n := 0
	for n < len(pattern) && pattern[len(pattern)-1-n] == '\\' {
		n++
	}
	return n%2 == 1
}

// File 报告相对路径为 rel 的文件是否参与复制。
func (f *Filter) File(rel string) bool {
	if f == nil {
		return true
	}
	return f.f.IncludeRemote(rel)
}

// Dir 报告是否需要进入相对路径为 rel 的目录。
// 不进入的目录，其中的文件自然都不参与复制。
func (f *Filter) Dir(rel string) bool {
	if f == nil {
		return true
	}
	// 只有 --exclude-if-present 才会让 rclone 的目录判定出错，cdsync 不用它。
	include, _ := f.dir(rel)
	return include
}
