// eval：内核集评测 harness。
// 每个内核目录含 expect.json: {"races":N,"known_fp":bool,"known_fn":bool,"note":"..."}
// TP/FP/FN 口径与 GoBench 一致：每内核一个 bug，报出即 TP（M1 不做位置一致性校验）。
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"gorace/internal/analyze"
)

type expect struct {
	Races   int    `json:"races"`
	KnownFP bool   `json:"known_fp"`
	KnownFN bool   `json:"known_fn"`
	Note    string `json:"note"`
}

type row struct {
	Name    string
	Expect  expect
	Issues  int
	Verdict string
	Note    string
}

func main() {
	root := "testdata/kernels"
	if len(os.Args) > 1 {
		root = os.Args[1]
	}
	dirs, _ := filepath.Glob(filepath.Join(root, "*"))
	sort.Strings(dirs)
	var rows []row
	tp, fp, fn, kfp, kfn := 0, 0, 0, 0, 0
	for _, d := range dirs {
		st, err := os.Stat(d)
		if err != nil || !st.IsDir() {
			continue
		}
		var ex expect
		data, err := os.ReadFile(filepath.Join(d, "expect.json"))
		if err != nil {
			continue
		}
		json.Unmarshal(data, &ex)
		res, err := analyze.Run(d, analyze.Config{})
		r := row{Name: filepath.Base(d), Expect: ex}
		if err != nil {
			r.Verdict = "ERR"
			r.Note = err.Error()
			rows = append(rows, r)
			continue
		}
		r.Issues = len(res.Issues)
		switch {
		case ex.Races > 0 && r.Issues > 0:
			r.Verdict = "TP"
			tp++
		case ex.Races > 0 && r.Issues == 0:
			r.Verdict = "FN"
			fn++
			if ex.KnownFN {
				kfn++
				r.Verdict = "FN(已知,M2)"
			}
		case ex.Races == 0 && r.Issues > 0:
			r.Verdict = "FP"
			fp++
			if ex.KnownFP {
				kfp++
				r.Verdict = "FP(已知,M2)"
			}
		default:
			r.Verdict = "TN"
		}
		rows = append(rows, r)
	}

	fmt.Printf("%-28s %-8s %-6s %-14s %s\n", "kernel", "expect", "issues", "verdict", "note")
	for _, r := range rows {
		fmt.Printf("%-28s %-8d %-6d %-14s %s\n", r.Name, r.Expect.Races, r.Issues, r.Verdict, r.Expect.Note)
	}
	total := tp + fp + fn
	prec := 0.0
	rec := 0.0
	if tp+fp > 0 {
		prec = float64(tp) / float64(tp+fp) * 100
	}
	if tp+fn > 0 {
		rec = float64(tp) / float64(tp+fn) * 100
	}
	fmt.Printf("\nTP=%d FP=%d(其中已知M2目标=%d) FN=%d(其中已知M2目标=%d)\n", tp, fp, kfp, fn, kfn)
	fmt.Printf("precision=%.1f%% recall=%.1f%% (n=%d)\n", prec, rec, total)
	// 扣除已知 M2 目标后的 M1 有效指标
	efp, efn := fp-kfp, fn-kfn
	eprec, erec := 100.0, 100.0
	if tp+efp > 0 {
		eprec = float64(tp) / float64(tp+efp) * 100
	}
	if tp+efn > 0 {
		erec = float64(tp) / float64(tp+efn) * 100
	}
	fmt.Printf("M1有效指标(扣除已知M2目标): precision=%.1f%% recall=%.1f%%\n", eprec, erec)

	// 落盘 JSON 供基线报告引用
	out, _ := json.MarshalIndent(map[string]any{
		"rows": rows, "tp": tp, "fp": fp, "fn": fn,
		"known_fp": kfp, "known_fn": kfn,
		"precision": prec, "recall": rec,
	}, "", "  ")
	os.MkdirAll("eval", 0755)
	os.WriteFile(filepath.Join("eval", "baseline-m1.json"), out, 0644)
}
