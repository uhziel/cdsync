package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/baidu-netdisk/baidu-drive-sdk-go/baidudriver/api"
	"github.com/baidu-netdisk/baidu-drive-sdk-go/baidudriver/scene"

	"cdsync/internal/baidu"
	"cdsync/internal/copier"
	"cdsync/internal/paths"
)

// listPageSize 是 ls 每页请求的条数，也是开放平台建议的上限。
const listPageSize = 1000

func loginCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fl, err := parseFlags(args, nil, nil)
	if err != nil {
		return cannotStart(stderr, err)
	}
	if len(fl.args) != 0 {
		return cannotStart(stderr, errors.New("用法: cdsync login"))
	}
	if _, err := baidu.CredentialsFromEnv(); err != nil {
		return cannotStart(stderr, err)
	}
	tokenPath, err := paths.TokenFile()
	if err != nil {
		return cannotStart(stderr, err)
	}
	if err := baidu.Login(ctx, tokenPath, stdout); err != nil {
		if ctx.Err() != nil {
			fmt.Fprintln(stderr, "\ncdsync: 已被中断")
			return exitInterrupted
		}
		fmt.Fprintln(stderr, "\ncdsync:", err)
		return exitFailed
	}
	return exitOK
}

func logoutCmd(args []string, stdout, stderr io.Writer) int {
	fl, err := parseFlags(args, nil, nil)
	if err != nil {
		return cannotStart(stderr, err)
	}
	if len(fl.args) != 0 {
		return cannotStart(stderr, errors.New("用法: cdsync logout"))
	}
	tokenPath, err := paths.TokenFile()
	if err != nil {
		return cannotStart(stderr, err)
	}
	if err := os.Remove(tokenPath); errors.Is(err, os.ErrNotExist) {
		fmt.Fprintln(stdout, "未登录")
	} else if err != nil {
		return cannotStart(stderr, err)
	} else {
		fmt.Fprintln(stdout, "已登出")
	}
	return exitOK
}

func aboutCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fl, err := parseFlags(args, nil, nil)
	if err != nil {
		return cannotStart(stderr, err)
	}
	if len(fl.args) != 0 {
		return cannotStart(stderr, errors.New("用法: cdsync about"))
	}
	sess, err := openSession(ctx)
	if err != nil {
		return cannotStart(stderr, err)
	}
	q, err := sess.Scene.Client().Nas.Quota(ctx, nil)
	if err != nil {
		fmt.Fprintln(stderr, "cdsync:", err)
		return exitFailed
	}
	fmt.Fprintf(stdout, "总容量:  %s\n已用:    %s\n剩余:    %s\n",
		copier.HumanBytes(q.Total), copier.HumanBytes(q.Used), copier.HumanBytes(q.Total-q.Used))
	return exitOK
}

func lsCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fl, err := parseFlags(args, nil, []string{"l"})
	if err != nil {
		return cannotStart(stderr, err)
	}
	if len(fl.args) != 1 {
		return cannotStart(stderr, errors.New("用法: cdsync ls bd:[子路径] [-l]"))
	}
	remote, err := baidu.ParseRemote(fl.args[0])
	if err != nil {
		return cannotStart(stderr, err)
	}
	sess, err := openSession(ctx)
	if err != nil {
		return cannotStart(stderr, err)
	}
	dir := remote.Path()
	long := fl.bools["l"]
	for start := 0; ; start += listPageSize {
		entries, err := sess.Scene.ListDir(ctx, dir, &scene.ListDirOptions{Order: "name", Start: start, Limit: listPageSize})
		if err != nil {
			if api.IsErrno(err, api.ErrnoPathNotExist) {
				fmt.Fprintf(stderr, "cdsync: 目录 %s 不存在\n", remote)
			} else {
				fmt.Fprintln(stderr, "cdsync:", err)
			}
			return exitFailed
		}
		for _, e := range entries {
			name, size := e.Filename, copier.HumanBytes(e.Size)
			if e.IsDir {
				name, size = name+"/", "-"
			}
			if !long {
				fmt.Fprintln(stdout, name)
				continue
			}
			mod := e.LocalMtime
			if mod == 0 {
				mod = e.Mtime
			}
			fmt.Fprintf(stdout, "%10s  %s  %s\n", size, time.Unix(mod, 0).Format("2006-01-02 15:04"), name)
		}
		if len(entries) < listPageSize {
			return exitOK
		}
	}
}
