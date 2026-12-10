# AGENTS.md

This file provides guidance to CodeBuddy Code when working with code in this repository.

## 项目概况

cdsync 是一个 Go 编写的命令行工具，把本地目录**单向复制**到百度网盘。目前只有百度网盘一个后端。模块名就是 `cdsync`，要求 Go 1.26+。

所有面向用户和协作者的文本（注释、错误信息、文档、提交描述）用中文；标识符用英文。

## 常用命令

```bash
go mod tidy
go build -ldflags "-X main.version=1.0.0" -o cdsync ./cmd/cdsync

go test ./...                                  # 全部测试
go test ./internal/copier -run TestRun -v      # 单个测试
go test ./internal/cli -run TestEndToEnd -v    # 端到端测试
go vet ./...
```

运行需要环境变量 `BAIDU_APP_KEY` 和 `BAIDU_SECRET_KEY`（`login`、`about`、`ls`、`copy` 都会读取，连 `--dry-run` 也要先打开登录状态）。可选 `CDSYNC_CONFIG_DIR` 覆盖配置目录（默认 `~/.config/cdsync`）。仓库根的 `mise.toml` 会从 `.env`、`.env.local` 加载变量。

根目录的 `cdsync` 二进制是构建产物，已在 `.gitignore` 中。

## 修改 Go 代码前

仓库带有 `use-modern-go` 技能（`.agents/skills/use-modern-go/SKILL.md`，由 `skills-lock.json` 锁定来源和版本）。写、改、重构 Go 代码之前先调用该技能，按它给出的目标 Go 版本规范来写；如果某条规范不适用，先看它的 `explain` 说明再决定跳过。

## 分层结构

依赖方向是单向的：`cli` → `copier` / `baidu` → `backend`。

- **`cmd/cdsync/main.go`**：只做三件事——注入 `version`、建立可被 SIGINT/SIGTERM 取消的 context、调用 `cli.Main` 并把返回值当退出码。
- **`internal/cli`**：命令分发与参数解析。用自己写的 `parseFlags`（`flags.go`），没有用 cobra/flag 包；选项可出现在位置参数前后，支持重复和 `--opt=value`。退出码集中定义在 `root.go`：0 上传与比对都成功（`--dry-run` 也算）、1 有失败或跳过、2 无法开始（含列举目标失败）、130 被中断。`copyCmd` 负责串起整个流程：解析参数 → 解析源（`resolveSource`，解析符号链接后的绝对路径）→ 解析目标 → 打开会话 → 跑引擎 → 打印失败列表、结算、耗时行和（发生过限流时的）限流汇总行；列举目标失败（`copier.ErrListFailed`）时退出码 2，不打印结算。`copy` 的所有输出走 stderr。
- **`internal/copier`**：复制引擎，不依赖百度网盘。
  - `engine.go`：`Run` 分四步。先用 `filepath.WalkDir` 扫描源目录，记下文件和它们所在的目录；扫描时先判文件名规则、再 `stat` 取大小判大小规则，两者都没拦下的才算待复制，被拦下的计入 `Filtered`（被大小规则拦下的另计 `FilteredBySize`），所以只为真有待复制文件的目录去列举目标；再把它们按层级组成一棵树（`buildTree`），逐层并发列举（`listLevel`，`Checkers` 个 worker）：上级目录列举过了，它没有的子目录必然是空的，连同之下的目录都不用比对，所以目标为空时只列一次应用目录；源里没有直接放着文件的中间目录，只在它下面的子目录不少于两个时才列（`dirNode.worth`），多于一个时列它一次能替掉每个子目录各一次的确认，只有一个时直接列子目录；然后按大小和修改时间（秒）比对，目标上有对应文件且两者都一致的计入 `Unchanged`，其余投递到带缓冲的 channel，由 `Transfers` 个 worker 消费。任何一个目录列举失败都返回 `ErrListFailed`，不传任何文件——部分列举结果不可信，拿它当依据会误判成全量重传。被限流后通过共享的 `gate` 让所有请求一起退避（5s 起逐次翻倍，每个请求最多重试 5 次），列举和上传共用。每次被限流、准备重试时经 `display` 留一行（“限流: 比对 <目录>，暂停 5 秒后重试”或“限流: 上传 <文件>，…”，目录相对于目标、文件相对于源），重试次数用尽的最后一次失败不留这一行。引擎给扫描源、比对目标、上传三个阶段计时（`Timing`：扫描从引擎开始运行时起算，比对从开始列举目标起算，上传从开始投递第一个文件起算；`Listed` 是实际向网盘发起过列举的目录数），并按请求种类汇总限流（`RateLimits`：比对、上传各记被拒并且重试了的次数，以及所有请求一起暂停的总时长——`gate.pause` 只把顺延出去的那段时长计入，所以同一段暂停只计一次，不按被暂停的请求数累加）。两者都只在引擎跑到上传结束时放进 `Stats`，扫描源失败、比对目标失败或被中断时为 nil。传输行（进度区里的那一行和结束时的结算行）里的用时和速度按 `uploadClock` 只算上传阶段，包含因限流而暂停的时间；逐个文件那一行的用时是该文件自己的。
  - `filter.go`：把 `--include`/`--exclude` 按固定顺序交给 rclone 的 `fs/filter`（`github.com/rclone/rclone`，ADR 0005）解析和匹配，自己不实现 glob。顺序语义很关键：排除的目录规则、全部 include、其余 exclude，出现任何 include 时隐含一条“排除一切”，首个匹配生效；这样被排除的目录连同里面的文件一起出局，与 rclone 原样不同。`--max-size` 也交给 rclone 的 `fs.SizeSuffix` 解析（裸数字按 KiB，`off` 表示不限），但大小由 `SizeFits` 单独判断，与名字规则是“同时满足”的关系，只有严格大于才算超出。`File`/`Dir`/`SizeFits` 是薄封装，路径不带前后斜杠；空规则和结尾落单的反斜杠由 cdsync 自己拒绝；rclone 的日志在 `NewFilter` 里接到 `io.Discard`，`copy` 的 stderr 上只能有 cdsync 自己的文本。改动这里必须补 `filter_test.go`，升级 rclone 时重跑它。
  - `progress.go`：唯一的输出出口 `display`，带互斥锁。终端里每 500ms 就地重绘底部进度区，非终端只保留逐文件行、限流行和结算行，两种输出的文本相同。限流行经 `note` 写出：终端里先擦掉进度区，写出这一行，再重画进度区，所以它留在屏幕上。列举目标期间，终端里的进度区只有一行“正在比对目标”，非终端不显示。结束时的结算行之后，`copyCmd` 在引擎返回后直接写出耗时行（`Timing.Line`，`--dry-run` 没有“上传”一段），发生过限流时再写限流汇总行（`RateLimits.Line`，只写发生过的那几种）；被中断或整次作废时这两行都不写。终端判定和 ANSI 开关在 `terminal_unix.go` / `terminal_windows.go`。
- **`internal/backend`**：引擎需要的最小网盘接口（`MkdirAll`、`Upload`、`List`，`List` 同时返回下一层的文件和子目录名）和错误分类 `Kind`（普通 / 超过单文件上限 / 被限流）。引擎靠分类决定“跳过”还是“退避重试”，不认识任何百度错误码。
- **`internal/baidu`**：后端实现。`backend.go` 把开放平台 errno 映射成 `backend.Kind`；`List` 分页列举目录，文件和子目录来自同一批请求，第一页返回 -9（目录不存在）当作空目录，翻页途中 -9 按失败处理，列举成功的目录记入缓存，之后的 `MkdirAll` 不再探测它；`remote.go` 解析 `bd:` 目标；`session.go` 负责读令牌、必要时续期、构造 SDK 客户端；`oauth.go` 自己实现设备码授权；`token.go` 管理令牌文件；`testhooks.go` 提供 `SetTestEndpoints` 把端点指向测试服务器。
- **`internal/paths`**：配置目录、令牌文件的位置。
- **`docs/adr/`**：架构决策记录，改核心行为前先读。

## 必须守住的不变量

以下几条来自 README 和 ADR，改代码时不要绕过：

1. **只做单向复制**：从不删除、移动或重命名网盘上已有的文件。目标端同名文件会被覆盖，仅此而已。
2. **以目标为依据，本地不保存状态**（ADR 0004）：判断哪些文件要传靠列举目标、比对大小和修改时间（网盘只记到秒，所以同一秒内改动且大小不变不会被发现）。本地只有令牌，没有清单，也没有并发锁。
3. **列举不完整就不上传**：任何一个目录列举失败，整次运行作废、退出码 2。`--dry-run` 同样要先列举目标，只是不上传。中断的运行不需要善后：已传的文件下次比对为未变化，没传的会被传。
4. **受开放平台限制，只能读写应用目录 `/apps/cdsync`**（`baidu.AppDir`）。`bd:` 指这个目录，不是网盘根目录。`ParseRemote` 拒绝 `..`，所以 `bd:` 解析出的路径总在应用目录之下，`MkdirAll` 不再额外校验。
5. **令牌是 0600 的明文 JSON**（ADR 0003），不用系统钥匙串，目的是容器/SSH/无桌面环境可用。SecretKey 不落盘，也不能出现在错误信息里（`oauth.exchange` 会把它替换成 `***`）。
6. **登录用设备码**（ADR 0002），不跑本地 HTTP 回调；轮询间隔最少 5 秒。

## 术语

改用户可见文案或新写文档时遵循 `GLOSSARY.md`：说“复制”而不是“同步/镜像”，说“源/目标/绑定/变化/未变化/被过滤/跳过”，并区分“被过滤”（用户要求，不告警）与“跳过”（超过单文件上限，算失败并告警）。

## 测试方式

测试不打真实网络。`internal/cli/e2e_test.go` 里的 `fakeBaidu` 用 `httptest` 模拟 OAuth 和设备码轮询、`uinfo`、`quota`、`list`、`precreate`，再通过 `baidu.SetTestEndpoints` 注入；它记下每个文件上传时的 size 和 `local_mtime`，`listing` 据此返回目标上的文件。`newE2E` 还会把 `CDSYNC_CONFIG_DIR` 指到临时目录。端到端测试直接调用 `Main`、断言退出码和输出片段，覆盖登录、dry-run、复制、二次复制跳过未变化、目标上被删的文件再传、列举失败退出码、失败退出码等场景。引擎测试在 `engine_test.go` 里用假的 `backend.Backend` 覆盖限流、超限、列举失败、文件在复制中变化等情况。

新增行为优先在既有 e2e 场景上补 `t.Run` 子测试，而不是另建一套脚手架。

## Agent skills

### Issue tracker

Issue 放在本仓库的 GitHub Issues，通过 `gh` CLI 操作。详见 `docs/agents/issue-tracker.md`。

### Triage labels

五个规范 triage 角色对应同名标签：`needs-triage`、`needs-info`、`ready-for-agent`、`ready-for-human`、`wontfix`。详见 `docs/agents/triage-labels.md`。

### Domain docs

单上下文布局：根目录 `GLOSSARY.md` 与 `docs/adr/`。详见 `docs/agents/domain.md`。

