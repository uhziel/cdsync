# cdsync — cloud drive sync

把本地目录复制到网盘。目前只支持百度网盘(https://github.com/baidu-netdisk/baidu-drive-sdk-go)，以后再考虑支持其他后端。

- 只实现单向复制：**从不删除、移动或重命名网盘上已有的文件**。
- **缓存网盘信息**：靠本地清单记录每个文件的 size + mtime，未变化的不传。不去网盘拉全量信息比对，避免过多请求。清单按“源 + 目标 + 账号”各存一份，放在 `~/.config/cdsync/manifests/` 下。代价是：网盘上的文件被手动删除或改动时，cdsync 不会发现。
- **随时随地能登录**：用设备码模式，终端直接显示用户码和授权地址。不需要起本地 HTTP 服务收回调，所以在容器、SSH 会话、无公网 IP 的机器上都能用。
- **令牌自己续期**：工具在本地判定 `access_token` 过期后自动用 `refresh_token` 换新

受百度网盘开放平台限制，应用只能读写自己的应用目录。所以 `bd:` 指的是 `/apps/{appname}`，在网盘里看到的位置是“我的应用数据/{appname}”。

## 准备

1. 到[百度网盘开放平台](https://pan.baidu.com/union)完成开发者认证并创建应用，拿到 **AppKey** 和 **SecretKey**。应用需通过上线审核。
2. 设置环境变量（每次运行都需要）：

```bash
export BAIDU_APP_KEY=你的AppKey
export BAIDU_SECRET_KEY=你的SecretKey
```

3. 要求 Go 1.26+。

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
cdsync copy ~/Documents bd:backups --transfers 4
cdsync copy ~/Documents bd: --dry-run
cdsync copy ~/Photos bd: --include .jpg,.png,.heic --exclude .tmp --progress

# 查看配额信息 / 网盘目录 / 登出
cdsync about
cdsync ls bd: -l
cdsync logout
```

`copy` 的源必须是目录。`--transfers` 是并发上传数，默认 3，取值 1–8。

## 退出码

| 退出码 | 含义 |
| --- | --- |
| 0 | 全部成功，或使用了 `--dry-run` |
| 1 | 有文件复制失败或被跳过 |
| 2 | 无法开始：未登录、缺少环境变量、源目录不存在、参数错误，或同一个“源 + 目标”已有 cdsync 在运行 |
| 130 | 被 Ctrl-C 中断 |
