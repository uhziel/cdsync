package manifest

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// Key 由账号、源、目标算出清单的文件名（不含扩展名）。
func Key(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}
