//go:build !windows

package copier

import (
	"io"
	"os"

	"golang.org/x/term"
)

func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	return term.IsTerminal(int(f.Fd()))
}

// enableANSI 在类 Unix 终端上什么都不用做。
func enableANSI(io.Writer) {}
