package analyze

import (
	"go/token"
	"go/types"
	"sort"
	"strings"

	"golang.org/x/tools/go/ssa"
)

// isTestEntry 判定测试入口函数：Test/Benchmark/Fuzz 前缀 + 唯一形参
// 为 *testing.T / *testing.B / *testing.F。
func isTestEntry(fn *ssa.Function) bool {
	name := fn.Name()
	if !strings.HasPrefix(name, "Test") && !strings.HasPrefix(name, "Benchmark") && !strings.HasPrefix(name, "Fuzz") {
		return false
	}
	if len(fn.Params) != 1 {
		return false
	}
	pt, ok := fn.Params[0].Type().(*types.Pointer)
	if !ok {
		return false
	}
	named, ok := pt.Elem().(*types.Named)
	if !ok {
		return false
	}
	obj := named.Obj()
	if obj.Pkg() == nil || obj.Pkg().Path() != "testing" {
		return false
	}
	return obj.Name() == "T" || obj.Name() == "B" || obj.Name() == "F"
}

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

// errgroupGoCallee 识别库中介 spawn（DC-1）：errgroup.Group.Go(f) 等价于 go f()，
// 但 SSA 里是一次普通方法调用，不由 *ssa.Go 表达，因此 M1 完全漏掉。
// 返回回调入口与协调对象（Group 的接收者），后者用于 Group.Wait 的隐式完成边。
func errgroupGoCallee(c *ssa.CallCommon) (*ssa.Function, ssa.Value) {
	if c.IsInvoke() || len(c.Args) < 2 {
		return nil, nil
	}
	f := c.StaticCallee()
	if f == nil {
		return nil, nil
	}
	if qualifiedName(f) != "golang.org/x/sync/errgroup.Group.Go" {
		return nil, nil // 扩展点：ants.Pool.Submit / conc.WaitGroup.Go 同构，可在此追加
	}
	return closureEntry(c.Args[1]), c.Args[0]
}

// afterFuncCallee 识别 time.AfterFunc(d, f)：回调在新 goroutine 中执行，
// 等价于延迟的 go f()（M5 R10b）。Timer.Stop 不等待回调，无隐式完成边。
func afterFuncCallee(c *ssa.CallCommon) *ssa.Function {
	if c.IsInvoke() || len(c.Args) < 2 {
		return nil
	}
	f := c.StaticCallee()
	if f == nil || qualifiedName(f) != "time.AfterFunc" {
		return nil
	}
	return closureEntry(c.Args[1])
}

// tRunCallee 识别 testing.T.Run/B.Run/F.Run(name, f)：仅当回调体内调用
// t.Parallel() 时子测试才与父测试/其他子测试并发（M5 R10b）；否则 t.Run
// 同步执行，走普通调用边（MakeClosure 逃逸传播已覆盖）。
func tRunCallee(c *ssa.CallCommon) *ssa.Function {
	if c.IsInvoke() || len(c.Args) < 2 {
		return nil
	}
	f := c.StaticCallee()
	if f == nil {
		return nil
	}
	switch qualifiedName(f) {
	case "testing.T.Run", "testing.B.Run", "testing.F.Run":
	default:
		return nil
	}
	entry := closureEntry(c.Args[2]) // 方法调用 Args[0]=接收者，[1]=name，[2]=f
	if entry == nil || !callsParallel(entry) {
		return nil
	}
	return entry
}

// callsParallel 判断函数体内是否直接调用 testing.*.Parallel。
func callsParallel(fn *ssa.Function) bool {
	for _, b := range fn.Blocks {
		for _, in := range b.Instrs {
			c, ok := in.(*ssa.Call)
			if !ok || c.Call.IsInvoke() {
				continue
			}
			f := c.Call.StaticCallee()
			if f == nil {
				continue
			}
			qn := qualifiedName(f)
			if strings.HasPrefix(qn, "testing.") && strings.HasSuffix(qn, ".Parallel") {
				return true
			}
		}
	}
	return false
}

// buildSites 提取 goroutine 站点并沿静态调用边 + 闭包创建边传播，
// 得到每个函数可能运行在哪些站点上（MHP 基础）。
//
// M2 增加：① 库中介 spawn（errgroup.Go）；② 循环展开 k=2，为循环内的
// spawn 额外生成一个克隆站点，使"同一站点不同迭代实例"的竞争可被判定。
func buildSites(fset *token.FileSet, res *resolver, funcs map[*ssa.Function]bool) ([]*Site, map[*ssa.Function][]int) {
	sites := []*Site{{ID: 0, Pos: token.Position{Filename: "-", Line: 0}}} // main 站点
	adj := map[*ssa.Function][]*ssa.Function{}
	entrySites := map[*ssa.Function][]int{}

	// M9-C3：调用目标闭包。合成方法值绑定包装器（fn.Pkg==nil）不在
	// funcs 内，其体内"包装器→真实方法"的调用边此前从不构建，导致
	// go Until(p.method,…) 的站点传播止于包装器、真实方法访问无站点
	// （k8s_88331/79631/81148/81091 漏报）。改为工作list：凡 addEdge
	// 发现的新目标函数都纳入边构建，保证间接调用链完整传播。
	processed := map[*ssa.Function]bool{}
	queued := map[*ssa.Function]bool{}
	var queue []*ssa.Function
	enqueue := func(fn *ssa.Function) {
		if fn != nil && !queued[fn] {
			queued[fn] = true
			queue = append(queue, fn)
		}
	}
	addEdge := func(from, to *ssa.Function) {
		if from != nil && to != nil {
			adj[from] = append(adj[from], to)
			// 仅合成包装器（Pkg==nil：方法值绑定 thunk/接口 thunk）需补建
			// 体内调用边；目标包函数已在初始队列，stdlib 体不分析（tainted
			// 盲区，避免站点爆炸）。
			if to.Pkg == nil {
				enqueue(to)
			}
		}
	}

	newSite := func(goInstr *ssa.Go, callInstr ssa.Instruction, entry *ssa.Function, pos token.Position, group string) int {
		s := &Site{ID: len(sites), Go: goInstr, Call: callInstr, Entry: entry, Pos: pos, Group: group}
		sites = append(sites, s)
		entrySites[entry] = append(entrySites[entry], s.ID)
		return s.ID
	}

	for _, fn := range sortedFuncs(funcs) {
		enqueue(fn)
	}
	for len(queue) > 0 {
		fn := queue[0]
		queue = queue[1:]
		if processed[fn] {
			continue
		}
		processed[fn] = true
		// main / init 归属站点 0
		if fn.Name() == "main" || fn.Name() == "init" {
			entrySites[fn] = append(entrySites[fn], 0)
		}
		// M9-B2：测试入口种子（用户批准零漏报优先）。此前仅 main/init
		// 有站点，TestXxx 函数体内的访问整体不可见（GoKer 全部内核以
		// Test 为入口 → moby_27037/22941 等写侧漏报）。每个测试入口
		// 独立站点（不与 main 共享站点 0，避免虚构 main↔test 顺序）。
		if isTestEntry(fn) {
			newSite(nil, nil, fn, fset.Position(fn.Pos()), "")
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				switch v := instr.(type) {
				case *ssa.Call:
					if !v.Call.IsInvoke() {
						if sc := v.Call.StaticCallee(); sc != nil {
							addEdge(fn, sc)
						} else {
							for _, f := range res.funcTargets(v.Call.Value) {
								addEdge(fn, f) // M9-C2 函数值流
							}
						}
					} else {
						for _, f := range res.invokeCallee[&v.Call] {
							addEdge(fn, f) // M5 R10c 去虚化；M8-A 多实现
						}
					}
					if entry, recv := errgroupGoCallee(&v.Call); entry != nil {
						grp := ""
						for _, l := range res.resolve(recv) {
							grp = chanKey(l.Key())
							break
						}
						newSite(nil, v, entry, fset.Position(v.Pos()), grp)
					}
					if entry := afterFuncCallee(&v.Call); entry != nil {
						newSite(nil, v, entry, fset.Position(v.Pos()), "")
					}
					if entry := tRunCallee(&v.Call); entry != nil {
						newSite(nil, v, entry, fset.Position(v.Pos()), "")
					}
				case *ssa.Defer:
					if !v.Call.IsInvoke() {
						if sc := v.Call.StaticCallee(); sc != nil {
							addEdge(fn, sc)
						} else {
							for _, f := range res.funcTargets(v.Call.Value) {
								addEdge(fn, f) // M9-C2 函数值流
							}
						}
					} else {
						for _, f := range res.invokeCallee[&v.Call] {
							addEdge(fn, f)
						}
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
					} else if fs := res.invokeCallee[&v.Call]; len(fs) == 1 {
						entry = fs[0]
					}
					if entry == nil {
						if mc, ok := v.Call.Value.(*ssa.MakeClosure); ok {
							entry, _ = mc.Fn.(*ssa.Function)
						}
					}
					if entry == nil {
						// M9-C2：函数值 spawn（go f()，f 为参数/字段函数值）
						if fs := res.funcTargets(v.Call.Value); len(fs) == 1 {
							entry = fs[0]
						}
					}
					if entry == nil {
						continue // 动态 spawn / 多实现 invoke 仍为盲区（DC-2）
					}
					newSite(v, nil, entry, fset.Position(v.Pos()), "")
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
		// M9-D：站点切片排序，消除 map 迭代序导致的 a.Sites 顺序抖动
		// （distinctSites 选取的 sa/sb 随之确定，siteDisjoint 结果确定）。
		ss := make([]int, 0, len(set))
		for s := range set {
			ss = append(ss, s)
		}
		sort.Ints(ss)
		out[fn] = ss
	}

	// M2 循环展开 k=2 + M5 R9 多实例传播：
	// 一个站点是"多实例"当且仅当
	//   ① spawn 指令位于语法循环内（同一 go 语句多次迭代启动）；或
	//   ② spawn 指令所在函数可运行在某个多实例站点上——父协程的多个实例
	//     可并发运行，其体内的同一条 go 语句因此也有多个并发实例
	//     （嵌套 spawn：循环 → 外层协程 → 内层 go，内层不在语法循环里）。
	// 每个多实例站点复制一份克隆站点，使"同一 go 语句不同实例"可配对。
	orig := len(sites)
	multi := make([]bool, orig)
	spawnFn := make([]*ssa.Function, orig)
	for i := 1; i < orig; i++ {
		sp := spawnInstrOf(sites[i])
		if sp == nil || sp.Block() == nil {
			continue
		}
		spawnFn[i] = sp.Block().Parent()
		if inLoop(sp.Block()) {
			multi[i] = true
		}
	}
	for changed := true; changed; {
		changed = false
		for i := 1; i < orig; i++ {
			if multi[i] || spawnFn[i] == nil {
				continue
			}
			for _, p := range out[spawnFn[i]] {
				if p > 0 && p < orig && multi[p] {
					multi[i] = true
					changed = true
					break
				}
			}
		}
	}
	for i := 1; i < orig; i++ {
		if !multi[i] {
			continue
		}
		s := sites[i]
		cl := &Site{ID: len(sites), Go: s.Go, Call: s.Call, Entry: s.Entry, Pos: s.Pos, CloneOf: s.ID, Group: s.Group}
		sites = append(sites, cl)
		for fn, ss := range out {
			for _, x := range ss {
				if x == s.ID {
					out[fn] = append(out[fn], cl.ID)
					break
				}
			}
		}
	}

	return sites, out
}

