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

依赖方向是单向的：`cli` → `copier` / `manifest` / `baidu` → `backend`。

- **`cmd/cdsync/main.go`**：只做三件事——注入 `version`、建立可被 SIGINT/SIGTERM 取消的 context、调用 `cli.Main` 并把返回值当退出码。
- **`internal/cli`**：命令分发与参数解析。用自己写的 `parseFlags`（`flags.go`），没有用 cobra/flag 包；选项可出现在位置参数前后，支持重复和 `--opt=value`。退出码集中定义在 `root.go`：0 成功/ dry-run、1 有失败或跳过、2 无法开始、130 被中断。`copyCmd` 负责串起整个流程：解析参数 → 解析源（`resolveSource`，解析符号链接后的绝对路径）→ 解析目标 → 打开会话 → 取锁 → 载清单 → 跑引擎 → 打印失败列表与结算。`copy` 的所有输出走 stderr。
- **`internal/copier`**：复制引擎，不依赖百度网盘。
  - `engine.go`：`filepath.WalkDir` 扫描源目录，未变化（清单里 size 与 mtime 纳秒都一致）的文件直接计入 `Unchanged`，其余投递到带缓冲的 channel，由 `Transfers` 个 worker 消费。被限流后通过共享的 `gate` 让所有 worker 一起退避（5s 起逐次翻倍，单文件最多 5 次）。上传前后各 stat 一次，文件若在复制期间变化则不写入清单。只有扫描完整结束才调用 `Manifest.Retain` 清理已消失文件。
  - `filter.go`：把 rclone 风格的 include/exclude glob 编译成正则。顺序语义很关键：先全部 include 再全部 exclude，首个匹配生效；出现任何 include 时隐含一条“排除一切”；`/` 开头只匹配顶层，`/` 结尾是目录规则。改动这里必须对照 rclone 文档并补 `filter_test.go`。
  - `progress.go`：唯一的输出出口 `display`，带互斥锁。终端里每 500ms 就地重绘底部进度区，非终端只保留逐文件行和结算行。终端判定和 ANSI 开关在 `terminal_unix.go` / `terminal_windows.go`。
- **`internal/manifest`**：本地清单，按“账号 + 源 + 目标”用 SHA-256 命名（`key.go`）。JSON 通过临时文件 + rename 原子写入，每累计 200 条未落盘变更 flush 一次。`lock.go` 用平台文件锁保证同一绑定同时只有一个进程，锁随进程退出释放。
- **`internal/backend`**：引擎需要的最小网盘接口（`MkdirAll`、`Upload`）和错误分类 `Kind`（普通 / 超过单文件上限 / 被限流）。引擎靠分类决定“跳过”还是“退避重试”，不认识任何百度错误码。
- **`internal/baidu`**：后端实现。`backend.go` 把开放平台 errno 映射成 `backend.Kind`；`remote.go` 解析 `bd:` 目标；`session.go` 负责读令牌、必要时续期、构造 SDK 客户端；`oauth.go` 自己实现设备码授权；`token.go` 管理令牌文件；`testhooks.go` 提供 `SetTestEndpoints` 把端点指向测试服务器。
- **`internal/paths`**：配置目录、令牌文件、清单目录的位置。
- **`docs/adr/`**：架构决策记录，改核心行为前先读。

## 必须守住的不变量

以下几条来自 README 和 ADR，改代码时不要绕过：

1. **只做单向复制**：从不删除、移动或重命名网盘上已有的文件。目标端同名文件会被覆盖，仅此而已。
2. **复制时不查询网盘**（ADR 0001）：判断哪些文件要传只看本地清单，不列举远端目录。清单是缓存而非真相，远端被手动改动不会被发现。只有 `ls` 这类显式命令才列举网盘。
3. **清单只在文件成功复制后写入**，因此中断的运行不会漏文件；清单丢失意味着全量重传，启用 `--dry-run` 时不写清单。
4. **受开放平台限制，只能读写应用目录 `/apps/cdsync`**（`baidu.AppDir`）。`bd:` 指这个目录，不是网盘根目录；`MkdirAll` 会拒绝应用目录之外的路径。
5. **令牌是 0600 的明文 JSON**（ADR 0003），不用系统钥匙串，目的是容器/SSH/无桌面环境可用。SecretKey 不落盘，也不能出现在错误信息里（`oauth.exchange` 会把它替换成 `***`）。
6. **登录用设备码**（ADR 0002），不跑本地 HTTP 回调；轮询间隔最少 5 秒。

## 术语

改用户可见文案或新写文档时遵循 `GLOSSARY.md`：说“复制”而不是“同步/镜像”，说“源/目标/绑定/变化/未变化/未记录/被过滤/跳过”，并区分“被过滤”（用户要求，不告警）与“跳过”（超过单文件上限，算失败并告警）。

## 测试方式

测试不打真实网络。`internal/cli/e2e_test.go` 里的 `fakeBaidu` 用 `httptest` 模拟 OAuth 和设备码轮询、`uinfo`、`quota`、`list`、`precreate`，再通过 `baidu.SetTestEndpoints` 注入；`newE2E` 还会把 `CDSYNC_CONFIG_DIR` 指到临时目录。端到端测试直接调用 `Main`、断言退出码和输出片段，覆盖登录、dry-run、二次复制跳过未变化、失败退出码、并发锁等场景。引擎测试在 `engine_test.go` 里用假的 `backend.Backend` 覆盖限流、超限、文件在复制中变化等情况。

新增行为优先在既有 e2e 场景上补 `t.Run` 子测试，而不是另建一套脚手架。
