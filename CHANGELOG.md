# 更新日志

本文件记录本项目所有值得注意的更改。

格式基于 [Keep a Changelog 1.1.0](https://keepachangelog.com/zh-CN/1.1.0/)，
本项目遵循 [语义化版本 2.0.0](https://semver.org/lang/zh-CN/)。

## [Unreleased]

## [0.1.0] - 2026-12-07

Added

- 把本地目录单向复制到百度网盘，支持设备码登录、按大小与修改时间比对未变化文件、`--dry-run` 预演
- `--include` / `--exclude` 按 rclone 语法过滤文件，每个选项给一条规则、可重复
- `--max-size` 按文件大小过滤，裸数字按 KiB、`off` 表示不限

[Unreleased]: https://github.com/uhziel/cdsync/compare/0.1.0...HEAD
[0.1.0]: https://github.com/uhziel/cdsync/releases/tag/0.1.0
