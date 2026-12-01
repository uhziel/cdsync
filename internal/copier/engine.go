// Package copier 实现复制：把源目录里变化的文件上传到网盘。
package copier

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"cdsync/internal/backend"
)

// maxRateLimitRetries 是单个请求被限流后最多重试的次数。
const maxRateLimitRetries = 5

// rateLimitBackoff 是第一次被限流后的暂停时长，之后逐次翻倍。
var rateLimitBackoff = 5 * time.Second

// ErrListFailed 表示列举目标失败，整次运行作废，没有上传任何文件。
var ErrListFailed = errors.New("无法比对目标，没有上传任何文件")

// Options 是一次复制的参数。
type Options struct {
	Transfers int
	DryRun    bool
	Filter    *Filter
	Out       io.Writer // 进度和 dry-run 输出
}

// Stats 是一次复制的结算。
type Stats struct {
	Uploaded       int64    // 成功复制的文件数
	Bytes          int64    // 成功复制的字节数
	Unchanged      int64    // 未变化、没有复制的文件数
	Planned        int64    // dry-run 下本应复制的文件数
	Failed         int64    // 失败的文件数
	Skipped        int64    // 超过单文件上限被跳过的文件数
	Filtered       int64    // 被过滤的文件、符号链接、整棵被剪掉的目录，以及超过大小规则的文件
	FilteredBySize int64    // 其中被大小规则过滤的文件数，已计入 Filtered
	Failures       []string // 每个失败文件的说明
}

type task struct {
	rel   string // 相对源目录的路径，使用 /
	path  string // 本地绝对路径
	size  int64
	mtime int64 // 修改时间，Unix 秒；网盘只记到秒
}

// listing 是列举目标的进度，只在终端的进度区里显示。
type listing struct {
	active atomic.Bool
	done   atomic.Int64
	total  atomic.Int64
}

func (l *listing) line() string {
	return fmt.Sprintf("正在比对目标: 已列 %d / 共 %d 个目录", l.done.Load(), l.total.Load())
}

// counter 保存运行中的计数，可并发更新。
type counter struct {
	mu     sync.Mutex
	st     Stats
	active []activeFile // 正在复制的文件
}

func (c *counter) add(f func(*Stats)) {
	c.mu.Lock()
	f(&c.st)
	c.mu.Unlock()
}

func (c *counter) fail(rel string, err error) {
	c.add(func(s *Stats) {
		s.Failed++
		s.Failures = append(s.Failures, fmt.Sprintf("%s: %v", rel, err))
	})
}

func (c *counter) snapshot() Stats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.st
}

// gate 让所有请求在限流后一起暂停。
type gate struct {
	mu    sync.Mutex
	until time.Time
}

func (g *gate) wait(ctx context.Context) error {
	for {
		g.mu.Lock()
		d := time.Until(g.until)
		g.mu.Unlock()
		if d <= 0 {
			return nil
		}
		timer := time.NewTimer(d)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (g *gate) pauseFor(d time.Duration) {
	g.mu.Lock()
	if until := time.Now().Add(d); until.After(g.until) {
		g.until = until
	}
	g.mu.Unlock()
}

// Run 扫描 src，把变化的文件上传到 remoteBase 之下。
// 变化与否按目标判断：先扫描源，再列举目标里对应的目录，目标上没有对应文件、
// 或对应文件的大小和修改时间与源不一致的才复制。
// 全部目录列举成功后才开始上传；任何一个目录列举失败都返回 ErrListFailed，不传任何文件。
// ctx 被取消时立即停下。
func Run(ctx context.Context, be backend.Backend, src, remoteBase string, opt Options) (*Stats, error) {
	if opt.Transfers < 1 || opt.DryRun {
		// dry-run 由单个协程顺序打印，保证输出不交错。
		opt.Transfers = 1
	}
	c := &counter{}
	g := &gate{}
	var total atomic.Int64
	ls := &listing{}
	d := newDisplay(opt.Out, true) // 终端里一律用进度区；dry-run 只用到列举阶段的那一行

	stop, finished := make(chan struct{}), make(chan struct{})
	if opt.DryRun {
		close(finished)
	} else {
		go reportProgress(stop, finished, d, &total, c, ls, time.Now())
	}
	finish := func() {
		close(stop)
		<-finished
	}

	// 1. 扫描源。
	var files []task
	var dirs []string            // 需要列举的目标目录，按首次出现的顺序
	dirIndex := map[string]int{} // 目标目录在 dirs 里的下标
	walkErr := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if d == nil {
				return err
			}
			c.fail(displayRel(src, p), err)
			return nil
		}
		if p == src {
			return nil
		}
		rel := displayRel(src, p)
		switch {
		case d.IsDir():
			if !opt.Filter.Dir(rel) {
				c.add(func(s *Stats) { s.Filtered++ })
				return filepath.SkipDir
			}
			return nil
		case d.Type()&fs.ModeSymlink != 0 || !d.Type().IsRegular():
			c.add(func(s *Stats) { s.Filtered++ })
			return nil
		}
		// 先判名字：被名字规则排除的文件不必 stat。
		if !opt.Filter.File(rel) {
			c.add(func(s *Stats) { s.Filtered++ })
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		info, err := d.Info()
		if err != nil {
			c.fail(rel, err)
			return nil
		}
		if !opt.Filter.SizeFits(info.Size()) {
			c.add(func(s *Stats) {
				s.Filtered++
				s.FilteredBySize++
			})
			return nil
		}
		files = append(files, task{rel: rel, path: p, size: info.Size(), mtime: info.ModTime().Unix()})
		// 只列举确实有文件要比的目录；空的、或文件全被过滤的目录不用去问网盘。
		dir := path.Join(remoteBase, path.Dir(rel))
		if _, ok := dirIndex[dir]; !ok {
			dirIndex[dir] = len(dirs)
			dirs = append(dirs, dir)
		}
		return nil
	})
	if walkErr != nil {
		st := c.snapshot()
		if ctx.Err() != nil {
			finish()
			return &st, ctx.Err()
		}
		if !errors.Is(walkErr, context.Canceled) && !errors.Is(walkErr, context.DeadlineExceeded) {
			finish()
			return &st, fmt.Errorf("扫描源目录失败: %w", walkErr)
		}
	}

	// 2. 列举目标。部分结果不可信，所以任何一个目录失败都整次作废。
	remote := make([]map[string]backend.File, len(dirs))
	ls.total.Store(int64(len(dirs)))
	ls.active.Store(len(dirs) > 0)
	// dry-run 没有进度协程，列举期间自己把这一行画在终端里，列完再擦掉。
	if opt.DryRun && len(dirs) > 0 {
		d.showListing("正在比对目标")
	}
	lctx, cancel := context.WithCancelCause(ctx)
	pending := make(chan int)
	var wg sync.WaitGroup
	for range min(opt.Transfers, len(dirs)) {
		wg.Go(func() {
			for i := range pending {
				found, err := listDir(lctx, be, g, dirs[i])
				if err != nil {
					cancel(fmt.Errorf("%s: %w", dirs[i], err))
					return
				}
				remote[i] = found
				ls.done.Add(1)
			}
		})
	}
listing:
	for i := range dirs {
		select {
		case pending <- i:
		case <-lctx.Done():
			break listing
		}
	}
	close(pending)
	wg.Wait()
	if opt.DryRun {
		d.hideListing()
	}
	cause := context.Cause(lctx)
	cancel(nil)
	if ctx.Err() != nil || cause != nil {
		st := c.snapshot()
		finish()
		if ctx.Err() != nil {
			return &st, ctx.Err()
		}
		return &st, fmt.Errorf("%w: %w", ErrListFailed, cause)
	}
	ls.active.Store(false)

	// 3. 比对：目标上有对应文件，且大小和修改时间都一致，才算未变化。
	var queue []task
	var unchanged int64
	for _, f := range files {
		if r, ok := remote[dirIndex[path.Join(remoteBase, path.Dir(f.rel))]][path.Base(f.rel)]; ok && r.Size == f.size && r.ModTime == f.mtime {
			unchanged++
			continue
		}
		total.Add(f.size)
		queue = append(queue, f)
	}
	c.add(func(s *Stats) { s.Unchanged += unchanged })

	// 4. 上传。
	tasks := make(chan task, opt.Transfers*4)
	for range opt.Transfers {
		wg.Go(func() {
			worker(ctx, be, tasks, remoteBase, opt, g, c, d)
		})
	}
	for _, t := range queue {
		select {
		case tasks <- t:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
	}
	close(tasks)
	wg.Wait()
	finish()
	st := c.snapshot()
	return &st, nil
}

func worker(ctx context.Context, be backend.Backend, tasks <-chan task, remoteBase string, opt Options, g *gate, c *counter, d *display) {
	for t := range tasks {
		if ctx.Err() != nil {
			return
		}
		if opt.DryRun {
			fmt.Fprintf(opt.Out, "DRY-RUN: 将上传 %s\n", t.rel)
			c.add(func(s *Stats) {
				s.Planned++
				s.Bytes += t.size
			})
			continue
		}
		c.begin(t.rel, t.size)
		err := copyOne(ctx, be, g, t, remoteBase)
		st := c.end(t.rel, err)
		switch {
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			return
		case err != nil && backend.KindOf(err) == backend.KindOverSize:
			c.add(func(s *Stats) { s.Skipped++ })
		case err != nil:
			c.fail(t.rel, err)
		default:
			c.add(func(s *Stats) {
				s.Uploaded++
				s.Bytes += t.size
			})
		}
		d.show(st)
	}
}

// listDir 列举 dir，被限流时暂停后重试。
func listDir(ctx context.Context, be backend.Backend, g *gate, dir string) (map[string]backend.File, error) {
	for attempt := 0; ; attempt++ {
		if err := g.wait(ctx); err != nil {
			return nil, err
		}
		files, err := be.List(ctx, dir)
		if err == nil {
			return files, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if backend.KindOf(err) != backend.KindRateLimited || attempt >= maxRateLimitRetries {
			return nil, err
		}
		g.pauseFor(rateLimitBackoff << attempt)
	}
}

func copyOne(ctx context.Context, be backend.Backend, g *gate, t task, remoteBase string) error {
	remote := path.Join(remoteBase, t.rel)
	for attempt := 0; ; attempt++ {
		if err := g.wait(ctx); err != nil {
			return err
		}
		err := be.MkdirAll(ctx, path.Dir(remote))
		if err == nil {
			err = be.Upload(ctx, t.path, remote)
		}
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if backend.KindOf(err) != backend.KindRateLimited || attempt >= maxRateLimitRetries {
			return err
		}
		g.pauseFor(rateLimitBackoff << attempt)
	}
}

func displayRel(base, p string) string {
	rel, err := filepath.Rel(base, p)
	if err != nil {
		return p
	}
	return filepath.ToSlash(rel)
}
