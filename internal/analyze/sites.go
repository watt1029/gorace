package analyze

import (
	"go/token"

	"golang.org/x/tools/go/ssa"
)

// closureEscapes 判断闭包值是否有 go 语句之外的使用（调用/传参/存储等）。
func closureEscapes(mc *ssa.MakeClosure) bool {
	refs := mc.Referrers()
	if refs == nil {
		return true
	}
	for _, r := range *refs {
		if g, ok := r.(*ssa.Go); ok && g.Call.Value == mc {
			continue
		}
		return true
	}
	return false
}

// buildSites 提取 goroutine 站点并沿静态调用边 + 闭包创建边传播，
// 得到每个函数可能运行在哪些站点上（M1 的 MHP 基础：不同站点视为可能并行）。
func buildSites(fset *token.FileSet, funcs map[*ssa.Function]bool) ([]*Site, map[*ssa.Function][]int) {
	sites := []*Site{{ID: 0, Pos: token.Position{Filename: "-", Line: 0}}} // main 站点
	adj := map[*ssa.Function][]*ssa.Function{}
	entrySites := map[*ssa.Function][]int{}

	addEdge := func(from, to *ssa.Function) {
		if from != nil && to != nil {
			adj[from] = append(adj[from], to)
		}
	}

	for fn := range funcs {
		// main / init 归属站点 0
		if fn.Name() == "main" || fn.Name() == "init" {
			entrySites[fn] = append(entrySites[fn], 0)
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				switch v := instr.(type) {
				case *ssa.Call:
					if !v.Call.IsInvoke() {
						addEdge(fn, v.Call.StaticCallee())
					}
				case *ssa.Defer:
					if !v.Call.IsInvoke() {
						addEdge(fn, v.Call.StaticCallee())
					}
				case *ssa.MakeClosure:
					if cf, ok := v.Fn.(*ssa.Function); ok {
						// 仅当闭包可能在创建者上下文被调用/逃逸时才传播创建者站点；
						// 只用于 go 语句的闭包仅运行在 spawn 站点。
						if closureEscapes(v) {
							addEdge(fn, cf)
						}
					}
				case *ssa.Go:
					var entry *ssa.Function
					if !v.Call.IsInvoke() {
						entry = v.Call.StaticCallee()
					}
					if entry == nil {
						if mc, ok := v.Call.Value.(*ssa.MakeClosure); ok {
							entry, _ = mc.Fn.(*ssa.Function)
						}
					}
					if entry == nil {
						continue // 库中介/动态 spawn：M1 盲区（DC-1 在 M2 补）
					}
					s := &Site{ID: len(sites), Go: v, Entry: entry, Pos: fset.Position(v.Pos())}
					sites = append(sites, s)
					entrySites[entry] = append(entrySites[entry], s.ID)
				}
			}
		}
	}

	// 传播：entrySites 沿调用边扩散
	funcSites := map[*ssa.Function]map[int]bool{}
	type item struct {
		fn *ssa.Function
		s  int
	}
	var wl []item
	for fn, ss := range entrySites {
		if funcSites[fn] == nil {
			funcSites[fn] = map[int]bool{}
		}
		for _, s := range ss {
			if !funcSites[fn][s] {
				funcSites[fn][s] = true
				wl = append(wl, item{fn, s})
			}
		}
	}
	for len(wl) > 0 {
		it := wl[0]
		wl = wl[1:]
		for _, callee := range adj[it.fn] {
			if funcSites[callee] == nil {
				funcSites[callee] = map[int]bool{}
			}
			if !funcSites[callee][it.s] {
				funcSites[callee][it.s] = true
				wl = append(wl, item{callee, it.s})
			}
		}
	}

	out := map[*ssa.Function][]int{}
	for fn, set := range funcSites {
		for s := range set {
			out[fn] = append(out[fn], s)
		}
	}
	return sites, out
}