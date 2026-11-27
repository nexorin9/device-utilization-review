// 命令 stressgen 生成压力集（规模与鲁棒性验证用，**不参与通过判定**）。
//
//	go run ./tests/stress/cmd/gen -out tests/stress/data
//
// 生成的目录在 .gitignore 的 data/ 规则内，不进版本库；需要时用本命令重跑。
package main

import (
	"flag"
	"fmt"
	"os"

	"device-utilization-review/tests/stress"
)

func main() {
	opts := stress.DefaultOptions()
	flag.StringVar(&opts.OutDir, "out", opts.OutDir, "输出目录")
	flag.IntVar(&opts.Devices, "devices", opts.Devices, "设备台数")
	flag.IntVar(&opts.Days, "days", opts.Days, "每台设备的天数")
	flag.IntVar(&opts.Dirty, "dirty", opts.Dirty, "脏行条数")
	flag.Int64Var(&opts.Seed, "seed", opts.Seed, "随机种子（同种子两次生成逐字节一致）")
	flag.Parse()

	man, err := stress.Generate(opts)
	if err != nil {
		fmt.Fprintln(os.Stderr, "生成压力集失败：", err)
		os.Exit(1)
	}
	fmt.Printf("压力集已生成：设备 %d 台 × %d 天，事实行 %d 行，脏行 %d 行\n",
		man.Devices, man.Days, man.Rows, man.DirtyRows)
	for _, f := range man.Files {
		fmt.Println("  ", f)
	}
	fmt.Println("提示：压力集不参与通过判定，不得用于计算准确率。")
}
