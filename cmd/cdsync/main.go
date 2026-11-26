// Command cdsync 把本地目录复制到百度网盘。
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"cdsync/internal/cli"
)

// version 由构建时通过 -ldflags "-X main.version=..." 注入。
var version = "dev"

func main() {
	cli.Version = version
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(cli.Main(ctx, os.Args[1:], os.Stdout, os.Stderr))
}
