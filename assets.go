// Package assets 把前端静态资源与设计令牌编译进二进制。
//
// 常驻服务形态要求「一个二进制挂多路摄入 + 浏览器实时看」，
// 因此界面文件不再从磁盘读：设计令牌与 web/static 全部走 go:embed，
// 部署时只需交付单个可执行文件。
package assets

import "embed"

// TokensCSS 是 design-system/tokens.css 的字节内容（设计令牌唯一真源）。
//
//go:embed design-system/tokens.css
var TokensCSS []byte

// StaticFS 是 web/static 目录的嵌入副本：应用外壳 index.html、样式表 styles.css
// 与本地图标 sprite icons/lucide.svg。路径形如 "web/static/index.html"。
//
//go:embed web/static
var StaticFS embed.FS
