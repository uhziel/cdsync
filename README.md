# cdsync — cloud drive sync

把本地目录复制到网盘。目前只支持百度网盘(https://github.com/baidu-netdisk/baidu-drive-sdk-go)，以后再考虑支持其他后端。

- 只实现单向复制：**从不删除、移动或重命名网盘上已有的文件**。
- **和网盘比对**：每次运行列举目标里对应的目录，按大小和修改时间判断哪些文件变了，未变化的不传。本地不保存任何状态（除了令牌），所以网盘上的文件被手动删除或改动也能被发现。代价是请求数与源里的目录数相当：有文件要比的目录各列举一次，源里没有直接放着文件的中间目录只在它下面的子目录不少于两个时才列举（上级目录里没有的子目录不用再去问，所以目标为空时只列一次），修改时间只精确到秒。
- **随时随地能登录**：用设备码模式，终端直接显示用户码和授权地址。不需要起本地 HTTP 服务收回调，所以在容器、SSH 会话、无公网 IP 的机器上都能用。
- **令牌自己续期**：工具在本地判定 `access_token` 过期后自动用 `refresh_token` 换新

受百度网盘开放平台限制，应用只能读写自己的应用目录。所以 `bd:` 指的是应用目录 `/apps/cdsync`，在网盘里看到的位置是“我的应用数据/cdsync”。

## 准备

1. 到[百度网盘开放平台](https://pan.baidu.com/union)完成开发者认证并创建应用，拿到 **AppKey** 和 **SecretKey**。应用需通过上线审核。
2. 设置环境变量（每次运行都需要）：

```bash
export BAIDU_APP_KEY=你的AppKey
export BAIDU_SECRET_KEY=你的SecretKey
```

3. 要求 Go 1.26+。

另有一个可选的环境变量 `CDSYNC_CONFIG_DIR`，用来改配置目录（默认 `~/.config/cdsync`）。

## 构建

```bash
go mod tidy
go build -ldflags "-X main.version=1.0.0" -o cdsync ./cmd/cdsync
```

## 用法

```bash
# 登录（令牌存到 ~/.config/cdsync/token.json，权限 0600）
cdsync login

# 参照 https://rclone.org/commands/rclone_copy/
cdsync copy ~/Documents bd:
cdsync copy ~/Documents bd:backups --transfers 4 --checkers 16
cdsync copy ~/Documents bd: --dry-run
cdsync copy ~/Photos bd: --include "*.jpg" --include "*.heic" --exclude "*.tmp"
cdsync copy ~/Movies bd: --max-size 4G

# 查看配额信息 / 网盘目录 / 登出
cdsync about
cdsync ls bd: -l
cdsync logout
```

`copy` 的源必须是目录。`--transfers` 是并发上传数，默认 3，取值 1–8；`--checkers` 是并发比对目标目录数，默认 8，取值 1–32。

`copy` 总会显示进度，不需要额外选项。每个文件复制完记一行（路径、大小、用时、速度；跳过和失败的也记一行），底部就地刷新进度区（已传输 / 总量、文件数、用时、速度，以及正在复制的文件），结束时留一行结算。输出不是终端时不刷新进度区，只保留逐文件的行和结算行。

上传之前会先列举目标来判断哪些文件要传。这段时间终端里的进度区只显示一行“正在比对目标”，输出不是终端时不显示。只要有一个目录列举失败，整次运行就作废，一个文件都不会传，退出码是 2。

### 过滤规则

`--include` 和 `--exclude` 的规则交给 [rclone](https://rclone.org/filtering/) 的过滤器解析，语法与 rclone 相同。每个选项带一条规则，可以重复：

```bash
cdsync copy ~/Photos bd: --include "*.jpg" --include "*.png" --include "*.heic" --exclude "*.tmp"
```

- **语法是 glob，区分大小写**：`*` 匹配不含 `/` 的任意字符，`**` 匹配含 `/` 的任意字符，`?` 匹配单个字符，`[a-z]` 是字符类，`{jpg,png}` 是备选项，`\` 用来转义。
- **以 `/` 开头的规则只匹配源目录的顶层**。不以 `/` 开头的规则匹配路径末尾的完整一段：`file.jpg` 匹配 `file.jpg` 和 `dir/file.jpg`，不匹配 `afile.jpg`。
- **以 `/` 结尾的规则是目录规则**。排除 `dir/` 等同于排除 `dir/**`，整个目录都不进。包含 `dir/` 只决定进入这个目录本身，子目录和文件仍要靠别的规则；要包含整个目录，写 `dir/**`。
- **先检查全部 `--include`，再检查全部 `--exclude`**，第一条匹配的规则生效。给了 `--include` 时，没被任何规则匹配到的文件都被排除。
- **排除的目录规则先于 `--include` 生效**：`--include "*.jpg" --exclude "secrets/"` 不会复制 `secrets/` 里的任何文件。这一点与 rclone 不同，原因见 [ADR 0005](docs/adr/0005-use-rclone-filter-with-directory-excludes-first.md)。

**大小规则**：`--max-size` 让文件大小也参与过滤，超过它的文件不复制。单位和后缀与 rclone 相同：裸数字按 KiB（`--max-size 100` 是 100 KiB，不是 100 字节），后缀 `B` 是字节，`K`、`M`、`G`、`T`、`P` 是 1024 的幂（也可以写 `KiB`、`MiB`），可以带小数，`off` 表示不限。大小恰好等于阈值的文件仍会复制。

```bash
cdsync copy ~/Movies bd: --max-size 4G
```

大小和文件名是“同时满足”的关系：没被 `--include`/`--exclude` 排除、并且没超过阈值的文件才复制。被大小规则过滤的文件算“被过滤”，不参与和目标比对，也不算失败。它和“单文件上限”是两回事：`--max-size` 设得比账号的上限还大时，超过上限的文件仍会去传，然后被跳过。

## 退出码

| 退出码 | 含义 |
| --- | --- |
| 0 | 上传和比对都成功（`--dry-run` 也算） |
| 1 | 有文件复制失败或被跳过 |
| 2 | 无法开始：未登录、缺少环境变量、源目录不存在、参数错误，或列举目标失败（`--dry-run` 同样） |
| 130 | 被 Ctrl-C 中断 |
