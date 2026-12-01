package cli

import (
	"fmt"
	"strings"
)

// flags 是解析后的命令行参数。
type flags struct {
	values map[string][]string // 需要值的选项，按出现顺序保存，可重复
	bools  map[string]bool
	args   []string // 位置参数
}

// last 返回选项最后一次出现时的值；没有出现时返回空串。
func (fl *flags) last(name string) string {
	v := fl.values[name]
	if len(v) == 0 {
		return ""
	}
	return v[len(v)-1]
}

// has 报告需要值的选项是否出现过，用来区分“没给”和“给了空值”。
func (fl *flags) has(name string) bool {
	_, ok := fl.values[name]
	return ok
}

// parseFlags 解析参数。选项可以出现在位置参数前后；-- 之后的参数都当作位置参数。
func parseFlags(args, valueNames, boolNames []string) (*flags, error) {
	fl := &flags{values: map[string][]string{}, bools: map[string]bool{}}
	values, bools := nameSet(valueNames), nameSet(boolNames)
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			fl.args = append(fl.args, args[i+1:]...)
			break
		}
		if a == "-" || !strings.HasPrefix(a, "-") {
			fl.args = append(fl.args, a)
			continue
		}
		name, value, hasValue := strings.Cut(strings.TrimLeft(a, "-"), "=")
		switch {
		case values[name]:
			if !hasValue {
				if i+1 >= len(args) {
					return nil, fmt.Errorf("选项 --%s 需要一个值", name)
				}
				i++
				value = args[i]
			}
			fl.values[name] = append(fl.values[name], value)
		case bools[name]:
			if hasValue {
				return nil, fmt.Errorf("选项 --%s 不接受值", name)
			}
			fl.bools[name] = true
		default:
			return nil, fmt.Errorf("未知的选项 %s", a)
		}
	}
	return fl, nil
}

func nameSet(names []string) map[string]bool {
	set := make(map[string]bool, len(names))
	for _, n := range names {
		set[n] = true
	}
	return set
}
