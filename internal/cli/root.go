// Package cli 实现命令行界面。
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"

	"cdsync/internal/baidu"
	"cdsync/internal/paths"
)

// 退出码。
const (
	exitOK          = 0   // 全部成功，或 dry-run
	exitFailed      = 1   // 有文件复制失败或被跳过
	exitCannotStart = 2   // 无法开始
	exitInterrupted = 130 // 被 Ctrl-C 中断
)

// Version 由 main 注入。
var Version = "dev"

const usageText = `cdsync 把本地目录复制到百度网盘，从不删除网盘上的文件。

用法:
  cdsync login
  cdsync logout
  cdsync about
  cdsync ls bd:[子路径] [-l]
  cdsync copy <源目录> bd:[子路径] [选项]
  cdsync --version

copy 总会显示进度，不需要额外选项。copy 的选项:
  --checkers N       并发比对目标目录数，默认 8，取值 1-32
  --transfers N      并发上传数，默认 3，取值 1-8
  --include 规则     只复制匹配的文件；可重复，规则语法同 rclone
  --exclude 规则     不复制匹配的文件；可重复，先检查 include 再检查 exclude
  --max-size 大小    超过这个大小的文件不复制；默认单位 KiB，off 表示不限
  --dry-run          只列出将要上传的文件

目标 bd: 指应用目录，在网盘里位于“我的应用数据/<应用目录名>”。
`

// Main 运行命令并返回退出码。
func Main(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stdout, usageText)
		return exitOK
	}
	switch args[0] {
	case "-h", "--help", "help":
		fmt.Fprint(stdout, usageText)
		return exitOK
	case "--version":
		fmt.Fprintln(stdout, "cdsync", Version)
		return exitOK
	case "login":
		return loginCmd(ctx, args[1:], stdout, stderr)
	case "logout":
		return logoutCmd(args[1:], stdout, stderr)
	case "about":
		return aboutCmd(ctx, args[1:], stdout, stderr)
	case "ls":
		return lsCmd(ctx, args[1:], stdout, stderr)
	case "copy":
		return copyCmd(ctx, args[1:], stderr)
	}
	fmt.Fprintf(stderr, "cdsync: 未知的命令 %q\n\n", args[0])
	fmt.Fprint(stderr, usageText)
	return exitCannotStart
}

func cannotStart(stderr io.Writer, err error) int {
	fmt.Fprintln(stderr, "cdsync:", err)
	return exitCannotStart
}

// openSession 打开登录状态，把“未登录”翻译成可操作的提示。
func openSession(ctx context.Context) (*baidu.Session, error) {
	tokenPath, err := paths.TokenFile()
	if err != nil {
		return nil, err
	}
	sess, err := baidu.Open(ctx, tokenPath)
	if errors.Is(err, baidu.ErrNotLoggedIn) {
		return nil, fmt.Errorf("%w，请先运行 cdsync login", err)
	}
	return sess, err
}
