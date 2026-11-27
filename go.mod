module device-utilization-review

go 1.22

// GB18030 / GBK 解码：Go 标准库不含中文多字节编码，院内厂商导出文件
// 常见 GB18030 与 UTF-8 混编，必须显式支持；x/text 为纯 Go 实现，无 cgo。
require golang.org/x/text v0.22.0

require (
	gopkg.in/yaml.v3 v3.0.1
	modernc.org/sqlite v1.34.5
)

require (
	github.com/dustin/go-humanize v1.0.1 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/mattn/go-isatty v0.0.20 // indirect
	github.com/ncruces/go-strftime v0.1.9 // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	golang.org/x/sys v0.22.0 // indirect
	modernc.org/libc v1.55.3 // indirect
	modernc.org/mathutil v1.6.0 // indirect
	modernc.org/memory v1.8.0 // indirect
)
