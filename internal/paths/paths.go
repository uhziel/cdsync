// Package paths 定位 cdsync 的配置文件。
package paths

import (
	"os"
	"path/filepath"
)

// ConfigDir 返回 cdsync 的配置目录，默认 ~/.config/cdsync，可用环境变量 CDSYNC_CONFIG_DIR 覆盖。
func ConfigDir() (string, error) {
	if d := os.Getenv("CDSYNC_CONFIG_DIR"); d != "" {
		return d, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "cdsync"), nil
}

// TokenFile 返回令牌文件的路径。
func TokenFile() (string, error) {
	dir, err := ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "token.json"), nil
}

// ManifestDir 返回存放清单的目录。
func ManifestDir() (string, error) {
	dir, err := ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "manifests"), nil
}
