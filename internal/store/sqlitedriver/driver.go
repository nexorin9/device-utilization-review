// Package sqlitedriver 只做一件事：把 SQLite 驱动注册进 database/sql。
//
// 为什么要单独拆一个包：事实库有 file 与 sqlite 两个后端，file 后端只用
// 标准库。驱动放在独立包里，事实库包本身就不依赖 modernc.org/sqlite ——
// 内网机器装不上驱动时，事实库包照样能编译（`go build ./internal/store`），
// 只有显式引入本包的构建才带 SQLite。
//
// 引入方：cmd/device-utilization-review（完整二进制）与 internal/store 的
// 测试。OpenSQLite 在驱动没注册时会给结构化错误，不会静默失败。
package sqlitedriver

import _ "modernc.org/sqlite" // 纯 Go 驱动，无需 cgo
