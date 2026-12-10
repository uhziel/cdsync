package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"cdsync/internal/baidu"
	"cdsync/internal/copier"
)

const (
	defaultTransfers = 3
	minTransfers     = 1
	maxTransfers     = 8

	defaultCheckers = 8
	minCheckers     = 1
	maxCheckers     = 32

	// maxFailureLines 是结算时最多列出多少个失败的文件。
	maxFailureLines = 50
)

func copyCmd(ctx context.Context, args []string, stderr io.Writer) int {
	const usage = "用法: cdsync copy <源目录> bd:[子路径] [选项]"
	fl, err := parseFlags(args, []string{"transfers", "checkers", "include", "exclude", "max-size"}, []string{"dry-run"})
	if err != nil {
		return cannotStart(stderr, err)
	}
	if len(fl.args) != 2 {
		return cannotStart(stderr, errors.New(usage))
	}

	transfers := defaultTransfers
	if v := fl.last("transfers"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < minTransfers || n > maxTransfers {
			return cannotStart(stderr, fmt.Errorf("--transfers 必须是 %d 到 %d 之间的整数", minTransfers, maxTransfers))
		}
		transfers = n
	}
	checkers := defaultCheckers
	if v := fl.last("checkers"); fl.has("checkers") {
		if v == "" {
			return cannotStart(stderr, errors.New("--checkers 的值不能为空"))
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < minCheckers || n > maxCheckers {
			return cannotStart(stderr, fmt.Errorf("--checkers 必须是 %d 到 %d 之间的整数", minCheckers, maxCheckers))
		}
		checkers = n
	}
	maxSize := fl.last("max-size")
	if fl.has("max-size") && maxSize == "" {
		return cannotStart(stderr, errors.New("--max-size 的值不能为空；不限请写 off"))
	}
	filter, err := copier.NewFilter(fl.values["include"], fl.values["exclude"], maxSize)
	if err != nil {
		return cannotStart(stderr, err)
	}
	src, err := resolveSource(fl.args[0])
	if err != nil {
		return cannotStart(stderr, err)
	}
	dest, err := baidu.ParseRemote(fl.args[1])
	if err != nil {
		return cannotStart(stderr, err)
	}

	sess, err := openSession(ctx)
	if err != nil {
		return cannotStart(stderr, err)
	}

	dryRun := fl.bools["dry-run"]
	st, err := copier.Run(ctx, baidu.NewBackend(sess), src, dest.Path(), copier.Options{
		Transfers: transfers,
		Checkers:  checkers,
		DryRun:    dryRun,
		Filter:    filter,
		Out:       stderr,
	})
	if err != nil {
		fmt.Fprintln(stderr, "cdsync:", err)
	}

	if n := len(st.Failures); n > 0 {
		shown := min(n, maxFailureLines)
		fmt.Fprintf(stderr, "以下 %d 个文件复制失败:\n", n)
		for _, f := range st.Failures[:shown] {
			fmt.Fprintln(stderr, "  "+f)
		}
		if n > shown {
			fmt.Fprintf(stderr, "  ……另有 %d 个\n", n-shown)
		}
	}

	switch {
	case ctx.Err() != nil:
		fmt.Fprintln(stderr, "cdsync: 已被中断")
		return exitInterrupted
	case errors.Is(err, copier.ErrListFailed):
		// 没有开始复制，也就没有结算可打。
		return exitCannotStart
	}
	printSummary(stderr, st, dryRun)
	if st.Timing != nil {
		fmt.Fprintln(stderr, st.Timing.Line(dryRun))
	}
	if st.RateLimits != nil {
		fmt.Fprintln(stderr, st.RateLimits.Line())
	}
	if err != nil || st.Failed+st.Skipped > 0 {
		return exitFailed
	}
	return exitOK
}

func resolveSource(arg string) (string, error) {
	resolved, err := filepath.EvalSymlinks(arg)
	if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("源目录不存在: %s", arg)
	}
	if err != nil {
		return "", err
	}
	// 源按解析符号链接后的绝对路径使用。
	src, err := filepath.Abs(resolved)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(src)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("源必须是目录: %s", arg)
	}
	return src, nil
}

func printSummary(w io.Writer, st *copier.Stats, dryRun bool) {
	if dryRun {
		fmt.Fprintf(w, "DRY-RUN: 将上传 %d 个 (%s)，未变化 %d 个，失败 %d 个，跳过 %d 个",
			st.Planned, copier.HumanBytes(st.Bytes), st.Unchanged, st.Failed, st.Skipped)
	} else {
		fmt.Fprintf(w, "复制完成: 上传 %d 个 (%s)，未变化 %d 个，失败 %d 个，跳过 %d 个",
			st.Uploaded, copier.HumanBytes(st.Bytes), st.Unchanged, st.Failed, st.Skipped)
	}
	if st.Filtered > 0 {
		fmt.Fprintf(w, "，被过滤 %d 个", st.Filtered)
		if st.FilteredBySize > 0 {
			fmt.Fprintf(w, "（超过大小规则 %d 个）", st.FilteredBySize)
		}
	}
	fmt.Fprintln(w)
}
