// Package copier 实现复制：把源目录里变化或未记录的文件上传到网盘。
package copier

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"cdsync/internal/backend"
	"cdsync/internal/manifest"
)

// maxRateLimitRetries 是单个文件被限流后最多重试的次数。
const maxRateLimitRetries = 5

// rateLimitBackoff 是第一次被限流后的暂停时长，之后逐次翻倍。
var rateLimitBackoff = 5 * time.Second

var errModified = errors.New("复制期间文件被修改，下次运行时会重传")

// Options 是一次复制的参数。
type Options struct {
	Transfers int
	DryRun    bool
	Filter    *Filter
	Out       io.Writer // 进度和 dry-run 输出
}

// Stats 是一次复制的结算。
type Stats struct {
	Uploaded  int64    // 成功复制的文件数
	Bytes     int64    // 成功复制的字节数
	Unchanged int64    // 未变化、没有复制的文件数
	Planned   int64    // dry-run 下本应复制的文件数
	Failed    int64    // 失败的文件数
	Skipped   int64    // 超过单文件上限被跳过的文件数
	Filtered  int64    // 被过滤的文件、符号链接，以及整棵被剪掉的目录
	Failures  []string // 每个失败文件的说明
}

type task struct {
	rel   string // 相对源目录的路径，使用 /
	path  string // 本地绝对路径
	size  int64
	mtime int64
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

// gate 让所有上传在限流后一起暂停。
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

// Run 扫描 src，把需要复制的文件上传到 remoteBase 之下，并把成功的文件记入清单。
// ctx 被取消时立即停下，已完成的进度仍然会落盘。
func Run(ctx context.Context, be backend.Backend, m *manifest.Manifest, src, remoteBase string, opt Options) (*Stats, error) {
	if opt.Transfers < 1 || opt.DryRun {
		// dry-run 由单个协程顺序打印，保证输出不交错。
		opt.Transfers = 1
	}
	c := &counter{}
	g := &gate{}
	var total atomic.Int64
	tasks := make(chan task, opt.Transfers*4)
	d := newDisplay(opt.Out, !opt.DryRun) // dry-run 自己逐行打印，不要进度区

	var wg sync.WaitGroup
	for range opt.Transfers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			worker(ctx, be, m, tasks, remoteBase, opt, g, c, d)
		}()
	}

	stop, finished := make(chan struct{}), make(chan struct{})
	if opt.DryRun {
		close(finished)
	} else {
		go reportProgress(stop, finished, d, &total, c, time.Now())
	}

	scanFailed := false // 有目录读不了时，没扫到的文件不能当作已不存在
	walkErr := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if d == nil {
				return err
			}
			c.fail(displayRel(src, p), err)
			scanFailed = true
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
		if !opt.Filter.File(rel) {
			c.add(func(s *Stats) { s.Filtered++ })
			return nil
		}
		info, err := d.Info()
		if err != nil {
			c.fail(rel, err)
			return nil
		}
		m.Touch(rel)
		if e, ok := m.Get(rel); ok && e.Size == info.Size() && e.ModTime == info.ModTime().UnixNano() {
			c.add(func(s *Stats) { s.Unchanged++ })
			return nil
		}
		total.Add(info.Size())
		select {
		case tasks <- task{rel: rel, path: p, size: info.Size(), mtime: info.ModTime().UnixNano()}:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	close(tasks)
	wg.Wait()
	close(stop)
	<-finished

	st := c.snapshot()
	if !opt.DryRun {
		// 只有扫描完整走完，才能断定没出现的文件确实已不存在。
		if walkErr == nil && !scanFailed {
			m.Retain()
		}
		if err := m.Flush(); err != nil {
			return &st, fmt.Errorf("清单写入失败: %w", err)
		}
	}
	if walkErr != nil && !errors.Is(walkErr, context.Canceled) && !errors.Is(walkErr, context.DeadlineExceeded) {
		return &st, fmt.Errorf("扫描源目录失败: %w", walkErr)
	}
	return &st, nil
}

func worker(ctx context.Context, be backend.Backend, m *manifest.Manifest, tasks <-chan task, remoteBase string, opt Options, g *gate, c *counter, d *display) {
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
		entry, err := copyOne(ctx, be, g, t, remoteBase)
		st := c.end(t.rel, err)
		switch {
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			return
		case err != nil && backend.KindOf(err) == backend.KindOverSize:
			c.add(func(s *Stats) { s.Skipped++ })
		case err != nil:
			c.fail(t.rel, err)
		default:
			if err := m.Put(t.rel, entry); err != nil {
				c.fail(t.rel, fmt.Errorf("已上传，但清单没能落盘: %w", err))
				st.err = err
			} else {
				c.add(func(s *Stats) {
					s.Uploaded++
					s.Bytes += t.size
				})
			}
		}
		d.show(st)
	}
}

func copyOne(ctx context.Context, be backend.Backend, g *gate, t task, remoteBase string) (manifest.Entry, error) {
	before, err := os.Stat(t.path)
	if err != nil {
		return manifest.Entry{}, err
	}
	remote := path.Join(remoteBase, t.rel)
	for attempt := 0; ; attempt++ {
		if err := g.wait(ctx); err != nil {
			return manifest.Entry{}, err
		}
		err = be.MkdirAll(ctx, path.Dir(remote))
		if err == nil {
			err = be.Upload(ctx, t.path, remote)
		}
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return manifest.Entry{}, ctx.Err()
		}
		if backend.KindOf(err) != backend.KindRateLimited || attempt >= maxRateLimitRetries {
			return manifest.Entry{}, err
		}
		g.pauseFor(rateLimitBackoff << attempt)
	}
	after, err := os.Stat(t.path)
	if err != nil {
		return manifest.Entry{}, err
	}
	if before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		return manifest.Entry{}, errModified
	}
	return manifest.Entry{Size: after.Size(), ModTime: after.ModTime().UnixNano()}, nil
}

func displayRel(base, p string) string {
	rel, err := filepath.Rel(base, p)
	if err != nil {
		return p
	}
	return filepath.ToSlash(rel)
}
