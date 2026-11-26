//go:build !windows

package copier

import (
	"io"
	"os"
)

func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// enableANSI 在类 Unix 终端上什么都不用做。
func enableANSI(io.Writer) {}
