package copier

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Filter 按 rclone 的规则决定哪些路径参与复制。
//
// 规则是 glob。先检查全部包含规则，再检查全部排除规则，首个匹配的规则生效；
// 给了包含规则时，没被任何规则匹配的文件一律排除。
type Filter struct {
	fileRules  []rule // 不以 / 结尾的规则，末尾可能有隐含的“排除一切”
	dirRules   []rule // 以 / 结尾的规则，只决定是否进入目录
	hasInclude bool
}

type rule struct {
	re      *regexp.Regexp
	include bool
	// dirRe 匹配可能含有符合本规则的文件的目录；nil 表示任何目录。
	// 只对以 / 开头的包含规则有意义，用来少遍历目录。
	dirRe *regexp.Regexp
}

// NewFilter 解析包含与排除规则，顺序与 rclone 一致。两者都为空时放行一切。
func NewFilter(include, exclude []string) (*Filter, error) {
	var f Filter
	add := func(patterns []string, include bool, flag string) error {
		for _, pattern := range patterns {
			r, err := compile(pattern)
			if err != nil {
				return fmt.Errorf("%s 的规则 %q 无效: %w", flag, pattern, err)
			}
			r.include = include
			if strings.HasSuffix(pattern, "/") {
				f.dirRules = append(f.dirRules, r)
			} else {
				f.fileRules = append(f.fileRules, r)
			}
			f.hasInclude = f.hasInclude || include
		}
		return nil
	}
	if err := add(include, true, "--include"); err != nil {
		return nil, err
	}
	if err := add(exclude, false, "--exclude"); err != nil {
		return nil, err
	}
	if f.hasInclude {
		// rclone 在有任何 --include 时隐含一条“排除一切”。
		f.fileRules = append(f.fileRules, rule{re: regexp.MustCompile(".*")})
	}
	return &f, nil
}

// File 报告相对路径为 rel 的文件是否参与复制。
func (f *Filter) File(rel string) bool {
	if f == nil {
		return true
	}
	// 目录规则对它的全部子目录生效：被排除的目录里的文件一律不参与。
	parts := strings.Split(rel, "/")
	for i := 1; i < len(parts); i++ {
		if include, found := f.dirRule(strings.Join(parts[:i], "/")); found && !include {
			return false
		}
	}
	for _, r := range f.fileRules {
		if r.re.MatchString(rel) {
			return r.include
		}
	}
	return true
}

// Dir 报告是否需要进入相对路径为 rel 的目录。
// 不进入的目录，其中的文件自然都不参与复制。
func (f *Filter) Dir(rel string) bool {
	if f == nil {
		return true
	}
	if include, found := f.dirRule(rel); found {
		return include
	}
	if !f.hasInclude {
		return true
	}
	for _, r := range f.fileRules {
		if r.include && (r.dirRe == nil || r.dirRe.MatchString("/"+rel+"/")) {
			return true
		}
	}
	return false
}

// dirRule 用目录规则判断相对路径为 dir 的目录。found 为 false 表示没有规则匹配它。
func (f *Filter) dirRule(dir string) (include, found bool) {
	p := dir + "/"
	for _, r := range f.dirRules {
		if r.re.MatchString(p) {
			return r.include, true
		}
	}
	return false, false
}

// compile 把一条规则编译成匹配相对路径的正则。
func compile(pattern string) (rule, error) {
	isDir := strings.HasSuffix(pattern, "/")
	body := strings.TrimSuffix(pattern, "/")
	anchored := strings.HasPrefix(body, "/")
	body = strings.TrimPrefix(body, "/")
	if body == "" {
		return rule{}, errors.New("规则不能为空")
	}
	expr, err := globExpr(body)
	if err != nil {
		return rule{}, err
	}
	// 以 / 开头的规则只匹配顶层；其余规则匹配路径末尾的完整一段。
	// 目录规则对它的全部子目录生效。
	head, tail := "(?:^|/)", "$"
	if anchored {
		head = "^"
	}
	if isDir {
		tail = "/.*$"
	}
	r := rule{re: regexp.MustCompile(head + expr + tail)}
	if anchored && !isDir {
		// 只有这个规则所在目录及其子目录才可能有匹配的文件。
		if i := strings.LastIndex(body, "/"); i >= 0 {
			prefix, err := globExpr(body[:i+1] + "**")
			if err != nil {
				return rule{}, err
			}
			r.dirRe = regexp.MustCompile("^/" + prefix + "$")
		} else {
			// 规则只匹配顶层的文件，任何子目录都不用进。
			r.dirRe = regexp.MustCompile("^$")
		}
	}
	return r, nil
}

// globExpr 把 rclone 风格的 glob 翻译成正则表达式。
func globExpr(s string) (string, error) {
	var b strings.Builder
	for i := 0; i < len(s); {
		switch s[i] {
		case '*':
			if strings.HasPrefix(s[i:], "**") {
				b.WriteString(".*")
				i += 2
			} else {
				b.WriteString("[^/]*")
				i++
			}
		case '?':
			b.WriteString("[^/]")
			i++
		case '\\':
			if i+1 >= len(s) {
				return "", errors.New("反斜杠后面没有字符")
			}
			// rclone 把 \d \D \s \S \w \W 当作字符类，其余字符按字面匹配。
			if c := s[i+1]; strings.ContainsRune("dDsSwW", rune(c)) {
				b.WriteString("\\" + string(c))
			} else {
				b.WriteString(regexp.QuoteMeta(s[i+1 : i+2]))
			}
			i += 2
		case '[':
			j := i + 1
			if j < len(s) && (s[j] == '^' || s[j] == '!') {
				j++
			}
			if j < len(s) && s[j] == ']' {
				j++
			}
			for j < len(s) && s[j] != ']' {
				if s[j] == '\\' {
					j++
				}
				j++
			}
			if j >= len(s) || j == i+1 {
				return "", errors.New("字符类缺少 ] 或为空")
			}
			class := s[i+1 : j]
			if strings.HasPrefix(class, "!") {
				class = "^" + class[1:]
			}
			b.WriteString("[" + class + "]")
			i = j + 1
		case '{':
			if strings.HasPrefix(s[i:], "{{") {
				end := strings.Index(s[i:], "}}")
				if end < 0 {
					return "", errors.New("{{ 缺少 }}")
				}
				b.WriteString(s[i+2 : i+end])
				i += end + 2
				break
			}
			end := closingBrace(s, i)
			if end < 0 {
				return "", errors.New("{ 缺少 }")
			}
			var alts []string
			for _, alt := range splitAlternatives(s[i+1 : end]) {
				expr, err := globExpr(alt)
				if err != nil {
					return "", err
				}
				alts = append(alts, expr)
			}
			b.WriteString("(?:" + strings.Join(alts, "|") + ")")
			i = end + 1
		default:
			r, size := utf8.DecodeRuneInString(s[i:])
			b.WriteString(regexp.QuoteMeta(string(r)))
			i += size
		}
	}
	return b.String(), nil
}

// closingBrace 返回与 s[start] 的 { 配对的 } 的下标。
func closingBrace(s string, start int) int {
	depth := 0
	for j := start; j < len(s); j++ {
		switch s[j] {
		case '\\':
			j++
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return j
			}
		}
	}
	return -1
}

// splitAlternatives 按不在括号内的逗号拆分备选项。
func splitAlternatives(s string) []string {
	var parts []string
	depth, last := 0, 0
	for j := 0; j < len(s); j++ {
		switch s[j] {
		case '\\':
			j++
		case '{', '[':
			depth++
		case '}', ']':
			depth--
		case ',':
			if depth == 0 {
				parts = append(parts, s[last:j])
				last = j + 1
			}
		}
	}
	return append(parts, s[last:])
}
