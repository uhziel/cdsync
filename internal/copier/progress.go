package copier

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"cdsync/internal/backend"
)

// HumanBytes 把字节数写成便于阅读的形式。
func HumanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %siB", float64(n)/float64(div), "KMGTPE"[exp:exp+1])
}

// activeFile 是正在复制的文件。
type activeFile struct {
	rel  string
	size int64
	at   time.Time
}

// fileStatus 是一个文件的复制结果，err 为空表示成功。
type fileStatus struct {
	rel     string
	size    int64
	elapsed time.Duration
	err     error
}

// fileLine 把一个文件的复制结果写成一行。
func fileLine(st fileStatus) string {
	switch {
	case st.err == nil:
		speed := float64(st.size) / max(st.elapsed.Seconds(), 0.001)
		return fmt.Sprintf("%s  %s  用时 %s  %s/s", st.rel, HumanBytes(st.size), formatDuration(st.elapsed), HumanBytes(int64(speed)))
	case backend.KindOf(st.err) == backend.KindOverSize:
		return fmt.Sprintf("跳过 %s: %v", st.rel, st.err)
	default:
		return fmt.Sprintf("失败 %s: %v", st.rel, st.err)
	}
}

// begin 记录一个文件开始复制。
func (c *counter) begin(rel string, size int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.active = append(c.active, activeFile{rel: rel, size: size, at: time.Now()})
}

// end 记录一个文件复制结束并返回它的结果，供展示。
func (c *counter) end(rel string, err error) fileStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, a := range c.active {
		if a.rel == rel {
			c.active = append(c.active[:i], c.active[i+1:]...)
			return fileStatus{rel: rel, size: a.size, elapsed: time.Since(a.at), err: err}
		}
	}
	return fileStatus{rel: rel, err: err}
}

func (c *counter) activeList() []activeFile {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]activeFile(nil), c.active...)
}

// display 是复制过程的唯一出口，进度协程和上传协程都经它写，靠 mu 保证不交错。
type display struct {
	mu     sync.Mutex
	out    io.Writer
	live   bool   // 输出是终端：文件行逐个留在屏幕上，进度区在底部就地刷新
	height int    // 进度区当前占着屏幕上最后 height 行
	redraw func() // 重新画出进度区，须在持有 mu 时调用
}

func newDisplay(out io.Writer, live bool) *display {
	if live && isTerminal(out) {
		enableANSI(out)
		return &display{out: out, live: true}
	}
	return &display{out: out}
}

// showListing 画出列举进度的一行。dry-run 不跑进度协程，用它在列举期间提示。
func (d *display) showListing(line string) {
	if !d.live {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	// 这一行就是此时的进度区：有别的行写到屏幕上之后，它要跟着重画。
	d.redraw = func() { d.draw(line) }
	d.redraw()
}

// hideListing 擦掉 showListing 画出的那一行，之后不再重画它。
func (d *display) hideListing() {
	if !d.live {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.redraw = nil
	d.erase()
}

// show 写出一个文件的复制结果。
func (d *display) show(st fileStatus) {
	d.note(fileLine(st))
}

// note 写出一行留在屏幕上的文本。终端里先擦掉进度区，写出这一行，再重画进度区，
// 所以它不会被进度区的刷新冲掉；输出不是终端时直接写出。
func (d *display) note(line string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.live {
		fmt.Fprintln(d.out, line)
		return
	}
	d.erase()
	fmt.Fprintln(d.out, line)
	if d.redraw != nil {
		d.redraw()
	}
}

func (d *display) refresh() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.redraw != nil {
		d.redraw()
	}
}

// draw 擦掉旧的进度区再画新的，须在持有 mu 时调用。
func (d *display) draw(lines ...string) {
	d.erase()
	for _, l := range lines {
		fmt.Fprintln(d.out, l)
	}
	d.height = len(lines)
}

// erase 让光标回到进度区的第一行，并清除到屏幕末尾。
func (d *display) erase() {
	if d.height > 0 {
		fmt.Fprintf(d.out, "\x1b[%dA\r\x1b[J", d.height)
		d.height = 0
	}
}

// uploadClock 是上传阶段的计时起点，传输行的用时和速度按它计算，不含扫描源和比对目标。
type uploadClock struct {
	mu    sync.Mutex
	start time.Time // 零值表示还没开始上传
}

// begin 记下上传开始的时刻并返回它，此后 elapsed 才开始增长。
func (u *uploadClock) begin() time.Time {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.start = time.Now()
	return u.start
}

// elapsed 返回上传阶段的墙上时间，包含因限流而暂停的时间；还没开始上传时为 0。
func (u *uploadClock) elapsed() time.Duration {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.start.IsZero() {
		return 0
	}
	return time.Since(u.start)
}

// reportProgress 展示进度，直到 stop 关闭，返回时关闭 finished。
// 列举目标期间，终端里的进度区只有一行“正在比对目标”，输出不是终端时不显示；
// 列举没有完成就结束时也不留结算行，因为什么都没有传。
// 上传期间终端里每 500ms 刷新底部的进度区：一行总量，加上每个正在复制的文件；
// 结束时把它换成一行结算。输出不是终端时不刷新，只写结束时的结算行，
// 逐个文件的行由 show 直接写出。
// 传输行里的用时和速度只按上传阶段计算，取自 clock；逐个文件那一行的用时是该文件自己的。
func reportProgress(stop <-chan struct{}, finished chan<- struct{}, d *display, total *atomic.Int64, c *counter, ls *listing, clock *uploadClock) {
	defer close(finished)
	status := func(label string) string {
		st := c.snapshot()
		elapsed := clock.elapsed()
		speed := float64(st.Bytes) / max(elapsed.Seconds(), 0.001)
		return fmt.Sprintf("%s %s / %s，已上传 %d 个，失败 %d，跳过 %d，用时 %s，速度 %s/s",
			label, HumanBytes(st.Bytes), HumanBytes(total.Load()), st.Uploaded, st.Failed, st.Skipped,
			formatDuration(elapsed), HumanBytes(int64(speed)))
	}
	if !d.live {
		<-stop
		if !ls.active.Load() {
			fmt.Fprintln(d.out, status("已传输:"))
		}
		return
	}

	d.mu.Lock()
	d.redraw = func() {
		if ls.active.Load() {
			d.draw(ls.line())
			return
		}
		lines := []string{status("传输中:")}
		for _, a := range c.activeList() {
			lines = append(lines, fmt.Sprintf("  正在复制 %s（%s，已用 %s）", a.rel, HumanBytes(a.size), formatDuration(time.Since(a.at))))
		}
		d.draw(lines...)
	}
	d.mu.Unlock()
	d.refresh()

	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			d.mu.Lock()
			d.redraw = nil
			if ls.active.Load() {
				d.erase()
			} else {
				d.draw(status("已传输:"))
			}
			d.mu.Unlock()
			return
		case <-ticker.C:
			d.refresh()
		}
	}
}

// Line 把各阶段的耗时写成一行；dry-run 没有上传一段。
func (t Timing) Line(dryRun bool) string {
	segs := []string{
		"扫描源 " + formatDuration(t.Scan),
		fmt.Sprintf("比对目标 %s（列举 %d 个目录）", formatDuration(t.Compare), t.Listed),
	}
	if !dryRun {
		segs = append(segs, "上传 "+formatDuration(t.Upload))
	}
	return "耗时: " + strings.Join(append(segs, "共 "+formatDuration(t.Total)), "，")
}

// Line 把限流的汇总写成一行，只写发生过的那几种。
func (r RateLimits) Line() string {
	var segs []string
	for _, k := range []struct {
		kind  reqKind
		tally RateLimitTally
	}{{compareReq, r.Compare}, {uploadReq, r.Upload}} {
		if k.tally.Count > 0 {
			segs = append(segs, fmt.Sprintf("%s %d 次（等待 %s）", k.kind, k.tally.Count, formatPause(k.tally.Wait)))
		}
	}
	return "限流: " + strings.Join(segs, "，")
}

// formatPause 写出限流后暂停的时长。暂停时长都是整秒，不到一分钟的整秒不带小数。
func formatPause(d time.Duration) string {
	if d%time.Second == 0 && d < time.Minute {
		return fmt.Sprintf("%d 秒", d/time.Second)
	}
	return formatDuration(d)
}

// formatDuration 用中文写时长：不到一分钟保留一位小数，便于看出很短的运行。
func formatDuration(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%.1f 秒", d.Seconds())
	}
	return fmt.Sprintf("%d 分 %d 秒", int(d.Minutes()), int(d.Seconds())%60)
}
