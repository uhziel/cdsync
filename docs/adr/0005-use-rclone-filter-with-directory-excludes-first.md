# 用 rclone 的过滤器解析规则，但排除的目录规则先于包含规则生效

`--include` 和 `--exclude` 的规则不再自己编译，改由 [rclone](https://github.com/rclone/rclone) 的 `fs/filter`（v1.76.0）解析和匹配。cdsync 只固定规则的顺序：排除的目录规则、全部包含规则、其余排除规则，最后在给了包含规则时补一条“排除一切”。这样 glob 语法、剪枝和 rclone 完全一致，而“被排除的目录连同里面的文件一起出局”这一条与 rclone 原样不同，是有意为之。

README 一直说规则“与 rclone 相同”，以前靠抄 rclone 文档里的例子当测试来保证。换成上游实现后，这句话由构造保证，手写的 glob 编译器也一并删掉。

## 考虑过的方案

- 保留手写实现：边角行为（`***`、`\q` 的处理，含 `**` 的规则是否剪枝）要逐条对照 rclone 追着改，每次都得重读 rclone 文档和源码。
- 原样使用 rclone 的 `--include`/`--exclude` 语义：rclone 先检查全部 include 再检查 exclude，所以 `--include "*.jpg" --exclude "secrets/"` 会把 `secrets/backup.jpg` 复制上去。它自己也在两者同时出现时打印一行 ERROR，说顺序不确定、建议改用 `--filter`。对一个从不删网盘文件的工具来说，例行复制把用户排除过的目录传上去是撤不回的，被否决。
- 同时提供 `--filter`、`--files-from` 等选项：见 [GLOSSARY.md](../../GLOSSARY.md) 对“过滤规则”的定义，这些会改变过滤规则的含义，不属于这次改动。

## 后果

- 代价是依赖：`go.mod` 多出 rclone 和 11 个间接依赖，其中 8 个进入构建；二进制去掉符号后从 7.40 MB 涨到 8.19 MB。升级 rclone 版本时重跑 `filter_test.go`。
- rclone 把含 `**` 的规则同时当作目录规则，剪枝比以前多。复制结果不变，“被过滤 N 个”这个数会比以前小。
- 以前被接受、rclone 拒绝的规则（`***`、`{{*.txt}}`、`\q`）现在报错、退出码 2。空规则 `""`、`"/"` 和结尾落单的反斜杠仍由 cdsync 自己拒绝：rclone 会把它们当成不匹配任何东西、排除一切、匹配字面的 `$`，而且都是静默的。
- 非法规则的报错是中文前缀加 rclone 的英文原因，退出码 2 不变。
- rclone 的日志走它自己的 logger。`NewFilter` 把它接到 `io.Discard`，因为 `copy` 的输出全部走 stderr，那里只能有 cdsync 自己的文本。
