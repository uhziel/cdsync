package baidu

import (
	"errors"
	"path"
	"strings"
)

// AppDir 是应用在网盘里的目录。开放平台只允许应用读写这个目录。
const AppDir = "/apps/cdsync"

// Prefix 是百度网盘目标的路径前缀。
const Prefix = "bd:"

// Remote 是解析后的目标：bd: 加应用目录下的一个子路径。
type Remote struct {
	// Sub 是应用目录下的子路径，"" 表示应用目录本身；总是规范化过的。
	Sub string
}

// ParseRemote 解析 bd: 形式的目标。bd: 与 bd:/ 视为同一目标；带 .. 的目标被拒绝。
func ParseRemote(s string) (Remote, error) {
	if !strings.HasPrefix(s, Prefix) {
		return Remote{}, errors.New("目标必须以 bd: 开头")
	}
	rest := strings.TrimPrefix(s, Prefix)
	for _, seg := range strings.Split(rest, "/") {
		if seg == ".." {
			return Remote{}, errors.New("目标不能包含 ..")
		}
	}
	return Remote{Sub: strings.TrimPrefix(path.Clean("/"+rest), "/")}, nil
}

// String 返回规范化后的目标写法。
func (r Remote) String() string { return Prefix + r.Sub }

// Path 返回目标在网盘上的实际路径。
func (r Remote) Path() string { return path.Join(AppDir, r.Sub) }
