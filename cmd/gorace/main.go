// gorace：Go 静态 data race 检测器（M1：mutex-only 基线）。
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"gorace/internal/analyze"
)

func main() {
	jsonOut := flag.Bool("json", false, "以 JSON 输出")
	audit := flag.Bool("audit", false, "审计模式（含低置信候选，M1 暂无）")
	flag.Parse()
	dir := flag.Arg(0)
	if dir == "" {
		dir = "."
	}
	res, err := analyze.Run(dir, analyze.Config{Audit: *audit})
	if err != nil {
		
		fmt.Fprintln(os.Stderr, "gorace:", err)
		os.Exit(2)
	}
	if *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		enc.Encode(res)
		return
	}
	for _, iss := range res.Issues {
		fmt.Printf("[%s] %s: %s\n", iss.Confidence, iss.LocDesc, iss.Reason)
		fmt.Printf("  A: %s (%s, site#%d, spawned@%s)\n", iss.A.Pos, iss.A.Kind, iss.A.Site, iss.A.Spawn)
		fmt.Printf("  B: %s (%s, site#%d, spawned@%s)\n", iss.B.Pos, iss.B.Kind, iss.B.Site, iss.B.Spawn)
	}
	fmt.Printf("== %d issue(s); sites=%d accesses=%d shared_locs=%d (wg_ops=%d chan_ops=%d 未建模, M2)\n",
		len(res.Issues), res.Stats["goroutine_sites"], res.Stats["accesses"],
		res.Stats["shared_locs"], res.Stats["wg_ops_seen"], res.Stats["chan_ops_seen"])
	if len(res.Issues) > 0 {
		os.Exit(1)
	}
}
