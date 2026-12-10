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
	"slices"
	"strings"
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
	Checkers  int // 并发比对目标目录数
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

	// Timing 是各阶段的耗时，只在引擎跑到上传结束时给出；扫描源失败、比对目标失败或被中断时为 nil。
	Timing *Timing

	// RateLimits 是被限流的汇总，与 Timing 同时给出；没有被限流过时为 nil。
	RateLimits *RateLimits
}

// RateLimits 是一次复制里被限流的汇总，比对和上传分开计。
type RateLimits struct {
	Compare RateLimitTally
	Upload  RateLimitTally
}

// RateLimitTally 是一类请求被限流的次数，和因此一起暂停的总时长。
type RateLimitTally struct {
	Count int           // 被限流并且重试了的请求数，每个被拒的请求计一次
	Wait  time.Duration // 这些请求一起暂停的总时长，同一段暂停只计一次
}

// Timing 是一次复制里各阶段的耗时。打开登录状态发生在引擎之前，不计时。
type Timing struct {
	Scan    time.Duration // 扫描源，从引擎开始运行时起算
	Compare time.Duration // 比对目标，从开始列举目标起算，包含纯本地的变化判断
	Upload  time.Duration // 上传，从开始投递第一个文件起算到最后一个文件结束
	Total   time.Duration // 引擎运行的全程
	Listed  int           // 实际向网盘发起过列举的目录数
}

type task struct {
	rel   string // 相对源目录的路径，使用 /
	path  string // 本地绝对路径
	size  int64
	mtime int64 // 修改时间，Unix 秒；网盘只记到秒
	di    int   // 所在目标目录在 dirs 里的下标
}

// listing 是列举目标的进度，只在终端的进度区里显示。
type listing struct {
	active atomic.Bool
	done   atomic.Int64 // 已有结论的目录：列过的，或由上级目录断定为空的
	total  atomic.Int64
	listed atomic.Int64 // 实际向网盘发起过列举的目录数，重试和翻页不重复计
}

func (l *listing) line() string {
	return fmt.Sprintf("正在比对目标: 已比对 %d / 共 %d 个目录", l.done.Load(), l.total.Load())
}

// dirNode 是要比对的一个目标目录。所有要比对的目录按层级组成一棵树：
// 上级目录列举过了，就知道哪些下级目录确实存在。
type dirNode struct {
	dir      string // 目标上的路径
	name     string // 目录名，根节点为空
	children []*dirNode
	needs    bool                    // 源里有文件要与这个目录比对
	files    map[string]backend.File // 列举成功后，其中的文件
	subdirs  map[string]bool         // 列举成功后，其中的子目录
}

// worth 报告 n 是否单独列举。有文件要比的目录必须列。没有文件要比的目录（源里没有
// 直接放在其中的文件）只在它下面的子目录不少于两个时才列：列它一次就知道这些子目录
// 哪些存在，省掉每个子目录各一次的确认，目标上还没有它们时尤其划算；它们都在时多花一次。
// 只有一个子目录时直接列那个子目录，不会更多。
func (n *dirNode) worth() bool {
	return n.needs || len(n.children) >= 2
}

// count 返回 n 及其之下需要比对的目录数。
func (n *dirNode) count() int {
	c := 0
	if n.needs {
		c++
	}
	for _, child := range n.children {
		c += child.count()
	}
	return c
}

// buildTree 把需要比对的目标目录 dirs 组成树，返回根和 dirs 里每个目录对应的节点。
// 源里没有直接放着文件的中间目录也补成节点，让上级和下级连得起来。
func buildTree(remoteBase string, dirs []string) (root *dirNode, nodes []*dirNode) {
	root = &dirNode{dir: remoteBase}
	nodes = make([]*dirNode, len(dirs))
	for i, dir := range dirs {
		n := root
		rel, _ := strings.CutPrefix(dir, remoteBase)
		for seg := range strings.SplitSeq(rel, "/") {
			if seg == "" {
				continue
			}
			if j := slices.IndexFunc(n.children, func(c *dirNode) bool { return c.name == seg }); j >= 0 {
				n = n.children[j]
				continue
			}
			child := &dirNode{dir: path.Join(n.dir, seg), name: seg}
			n.children = append(n.children, child)
			n = child
		}
		n.needs = true
		nodes[i] = n
	}
	return root, nodes
}

// listLevel 并发列举 level 里值得列举的目录，返回下一层要处理的目录：这一层的目录里
// 确实存在的子目录。不列的目录，它的子目录原样交给下一层。
// 上级目录列举过了却没有某个子目录，它就不存在、是空的，连同它之下的目录都不用比对。
// 任何一个目录列举失败就用 cancel 带上原因取消 lctx，返回 nil。
func listLevel(lctx context.Context, cancel context.CancelCauseFunc, be backend.Backend, g *gate, checkers int, ls *listing, d *display, remoteBase string, level []*dirNode) []*dirNode {
	var toList []*dirNode
	for _, n := range level {
		if n.worth() {
			toList = append(toList, n)
		}
	}
	pending := make(chan *dirNode)
	var wg sync.WaitGroup
	for range min(checkers, len(toList)) {
		wg.Go(func() {
			for n := range pending {
				files, subdirs, err := listDir(lctx, be, g, ls, d, targetRel(remoteBase, n.dir), n.dir)
				if err != nil {
					cancel(fmt.Errorf("%s: %w", n.dir, err))
					return
				}
				n.files, n.subdirs = files, subdirs
			}
		})
	}
dispatch:
	for _, n := range toList {
		select {
		case pending <- n:
		case <-lctx.Done():
			break dispatch
		}
	}
	close(pending)
	wg.Wait()
	if lctx.Err() != nil {
		return nil
	}

	next := make([]*dirNode, 0, len(level))
	for _, n := range level {
		if !n.worth() {
			next = append(next, n.children...)
			continue
		}
		if n.needs {
			ls.done.Add(1)
		}
		for _, c := range n.children {
			if n.subdirs[c.name] {
				next = append(next, c)
			} else {
				ls.done.Add(int64(c.count()))
			}
		}
	}
	return next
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

// gate 让所有请求在限流后一起暂停，并记下限流的次数和暂停了多久。
type gate struct {
	mu     sync.Mutex
	until  time.Time
	limits RateLimits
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

// pause 让所有请求从现在起暂停 d，已经有人在暂停中就顺延到更晚的时刻。
// 这次限流记在 kind 名下；耽误的时间只算顺延出去的那一段，同一段暂停不按被暂停的请求数累加。
func (g *gate) pause(kind reqKind, d time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	t := &g.limits.Compare
	if kind == uploadReq {
		t = &g.limits.Upload
	}
	t.Count++
	now := time.Now()
	until := now.Add(d)
	if !until.After(g.until) {
		return
	}
	// 已经有人在暂停中：只有超出原来暂停结束时刻的部分才是这次耽误的时间。
	start := now
	if g.until.After(start) {
		start = g.until
	}
	t.Wait += until.Sub(start)
	g.until = until
}

// limited 返回这次的限流汇总；没有被限流过时为 nil。
func (g *gate) limited() *RateLimits {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.limits == (RateLimits{}) {
		return nil
	}
	limits := g.limits
	return &limits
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
	opt.Checkers = max(1, opt.Checkers)
	start := time.Now()
	c := &counter{}
	g := &gate{}
	var total atomic.Int64
	ls := &listing{}
	d := newDisplay(opt.Out, true) // 终端里一律用进度区；dry-run 只用到列举阶段的那一行

	stop, finished := make(chan struct{}), make(chan struct{})
	clock := &uploadClock{}
	if opt.DryRun {
		close(finished)
	} else {
		go reportProgress(stop, finished, d, &total, c, ls, clock)
	}
	finish := func() {
		close(stop)
		<-finished
	}

	// 1. 扫描源。
	var files []task
	var dirs []string            // 需要比对的目标目录，按首次出现的顺序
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
		// 只列确实有文件要比的目录；空的、或文件全被过滤的目录不用去问网盘。
		dir := path.Join(remoteBase, path.Dir(rel))
		if _, ok := dirIndex[dir]; !ok {
			dirIndex[dir] = len(dirs)
			dirs = append(dirs, dir)
		}
		files = append(files, task{rel: rel, path: p, size: info.Size(), mtime: info.ModTime().Unix(), di: dirIndex[dir]})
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

	scanDone := time.Now()

	// 2. 列举目标。部分结果不可信，所以任何一个目录失败都整次作废。
	// 按层级列举：上级目录列举过了，它没有的子目录必然是空的，不必再去问。
	// 目标上还没有这些目录时，列一次应用目录就够了。
	root, nodes := buildTree(remoteBase, dirs)
	ls.total.Store(int64(len(dirs)))
	ls.active.Store(len(dirs) > 0)
	// dry-run 没有进度协程，列举期间自己把这一行画在终端里，列完再擦掉。
	if opt.DryRun && len(dirs) > 0 {
		d.showListing("正在比对目标")
	}
	lctx, cancel := context.WithCancelCause(ctx)
	level := []*dirNode{root}
	for len(level) > 0 && lctx.Err() == nil {
		level = listLevel(lctx, cancel, be, g, opt.Checkers, ls, d, remoteBase, level)
	}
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
		if r, ok := nodes[f.di].files[path.Base(f.rel)]; ok && r.Size == f.size && r.ModTime == f.mtime {
			unchanged++
			continue
		}
		total.Add(f.size)
		queue = append(queue, f)
	}
	c.add(func(s *Stats) { s.Unchanged += unchanged })

	compareDone := time.Now()

	// 4. 上传。没有文件要传时也算走过上传阶段，只是几乎不花时间。
	uploadStart := clock.begin()
	tasks := make(chan task, opt.Transfers*4)
	var wg sync.WaitGroup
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
	tm := &Timing{
		Scan:    scanDone.Sub(start),
		Compare: compareDone.Sub(scanDone),
		Upload:  time.Since(uploadStart),
		Total:   time.Since(start),
		Listed:  int(ls.listed.Load()),
	}
	finish()
	st := c.snapshot()
	if ctx.Err() == nil {
		st.Timing = tm
		st.RateLimits = g.limited()
	}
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
		err := copyOne(ctx, be, g, t, remoteBase, d)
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

// targetRel 返回目标上的目录相对于目标目录的写法，目标目录本身写作 .。
func targetRel(remoteBase, dir string) string {
	if rel, ok := strings.CutPrefix(dir, remoteBase+"/"); ok {
		return rel
	}
	return "."
}

// listDir 列举 dir，被限流时暂停后重试。rel 是 dir 相对于目标目录的写法，用在限流行里。
func listDir(ctx context.Context, be backend.Backend, g *gate, ls *listing, d *display, rel, dir string) (map[string]backend.File, map[string]bool, error) {
	// 一个目录只在这里计一次：被限流后的重试不经过这里，翻页在后端里。
	ls.listed.Add(1)
	for attempt := 0; ; attempt++ {
		if err := g.wait(ctx); err != nil {
			return nil, nil, err
		}
		files, subdirs, err := be.List(ctx, dir)
		if err == nil {
			return files, subdirs, nil
		}
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		if backend.KindOf(err) != backend.KindRateLimited || attempt >= maxRateLimitRetries {
			return nil, nil, err
		}
		wait := rateLimitBackoff << attempt
		d.note(rateLimitLine(compareReq, rel, wait))
		g.pause(compareReq, wait)
	}
}

// reqKind 是会被限流的请求的种类，值就是它在限流行和汇总行里的叫法。
type reqKind string

const (
	compareReq reqKind = "比对"
	uploadReq  reqKind = "上传"
)

// rateLimitLine 写出一个请求被限流、即将暂停后重试的那一行。
func rateLimitLine(kind reqKind, rel string, wait time.Duration) string {
	return fmt.Sprintf("限流: %s %s，暂停 %s后重试", kind, rel, formatPause(wait))
}

// copyOne 上传 t，被限流时暂停后重试。确认目录和上传文件的请求都算作上传。
func copyOne(ctx context.Context, be backend.Backend, g *gate, t task, remoteBase string, d *display) error {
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
		wait := rateLimitBackoff << attempt
		d.note(rateLimitLine(uploadReq, t.rel, wait))
		g.pause(uploadReq, wait)
	}
}

func displayRel(base, p string) string {
	rel, err := filepath.Rel(base, p)
	if err != nil {
		return p
	}
	return filepath.ToSlash(rel)
}
