package analyze

import (
	"fmt"
	"go/token"
	"sort"
	"strings"

	"golang.org/x/tools/go/ssa"
)

// M2 P4b：happens-before 图。
//
// 节点 = (站点, 指令)，站点 = goroutine 抽象上下文。边只表达 Go 内存模型
// 能保证的偏序，宁可少连边（少连边 → 多报，不是漏报；但会多报，所以连边要保守而充分）。
//
// 支持的边：
//  1. 站内程序序：同块指令序 + 跨块支配关系（支配 = 所有路径上都先执行，天然 sound）
//  2. 站内跨函数：call 点前后的传递（仅当该 callee 在该站点只有一个调用点，避免假 HB）
//  3. spawn：go 语句之前的父上下文 → 子站点入口（Go 内存模型保证）
//  4. WaitGroup：Done → 同对象 Wait（Wait 返回后可见 Done 之前的写）
//  5. channel：唯一 send→唯一 recv；close→所有 recv（多方通信不建边，避免假 HB）
//  6. Once：Do 回调体内 → Do 返回之后
//
// 未支持（M3+）：context cancel→Done、锁的 unlock→lock（由 lockset 承担）、
// 条件变量、原子操作、select 多路、库中介通信。

const maxHBNodes = 30000

type hbGraph struct {
	adj  map[string]map[string]struct{}
	memo map[[2]string]bool
	// onceBody：作为 sync.Once.Do 回调的函数——其体全局至多执行一次，
	// 跨实例自配对/同体互配对不构成竞态（M5）。
	onceBody map[*ssa.Function]bool
}

func newHBGraph() *hbGraph {
	return &hbGraph{adj: map[string]map[string]struct{}{}, memo: map[[2]string]bool{}, onceBody: map[*ssa.Function]bool{}}
}

func (g *hbGraph) register(n string) {
	if g.adj[n] == nil {
		g.adj[n] = map[string]struct{}{}
	}
}

func (g *hbGraph) size() int { return len(g.adj) }

func (g *hbGraph) addEdge(a, b string) {
	if a == "" || b == "" || a == b {
		return
	}
	g.register(a)
	g.register(b)
	if _, ok := g.adj[a][b]; ok {
		return
	}
	g.adj[a][b] = struct{}{}
	g.memo = map[[2]string]bool{} // 加边后缓存失效
}

// reaches 判断 b 是否在 a 之后（a →* b）。
func (g *hbGraph) reaches(a, b string) bool {
	if a == b {
		return false
	}
	key := [2]string{a, b}
	if v, ok := g.memo[key]; ok {
		return v
	}
	seen := map[string]bool{a: true}
	q := []string{a}
	found := false
	for len(q) > 0 {
		n := q[0]
		q = q[1:]
		if n == b {
			found = true
			break
		}
		for m := range g.adj[n] {
			if !seen[m] {
				seen[m] = true
				q = append(q, m)
			}
		}
	}
	g.memo[key] = found
	return found
}

func nodeKey(site int, in ssa.Instruction) string {
	return fmt.Sprintf("%d|%p", site, in)
}

func entryKey(site int) string { return fmt.Sprintf("%d|ENTRY", site) }

// siteNodes 返回该站点当前全部节点（快照，避免在边迭代期间修改 map）。
func (g *hbGraph) siteNodes(site int) []string {
	prefix := fmt.Sprintf("%d|", site)
	var out []string
	for n := range g.adj {
		if strings.HasPrefix(n, prefix) {
			out = append(out, n)
		}
	}
	return out
}

// instrBefore 判断 x 必然在 y 之前执行（同块序号 或 块支配）。
func instrBefore(x, y ssa.Instruction, order map[ssa.Instruction]int) bool {
	if x == nil || y == nil || x.Block() == nil || y.Block() == nil {
		return false
	}
	if x.Block() == y.Block() {
		ix, ok1 := order[x]
		iy, ok2 := order[y]
		return ok1 && ok2 && ix < iy
	}
	for b := y.Block(); b != nil; b = b.Idom() {
		if b == x.Block() {
			return true
		}
	}
	// M5 R5：分支内的写不支配汇聚块，但只要 x 不在任何环上（每次激活
	// 至多执行一次）且 y 从 x 可达，则 x 的任何一次执行必然先于 y：
	// 若 y 能先于 x，则 y→x 可达，与 x→y 构成经过 x 的环，和
	// !inLoop(x) 矛盾。由此覆盖 if/else 分支写 → 汇聚块后的 spawn。
	if !inLoop(x.Block()) && blockReaches(x.Block(), y.Block()) {
		return true
	}
	return false
}

// reachCache 缓存每个块的后继可达集（SSA 块指针在单次构建内稳定）。
var reachCache = map[*ssa.BasicBlock]map[*ssa.BasicBlock]bool{}

func blockReaches(from, to *ssa.BasicBlock) bool {
	if from == to {
		return true
	}
	set, ok := reachCache[from]
	if !ok {
		set = map[*ssa.BasicBlock]bool{}
		stack := []*ssa.BasicBlock{from}
		for len(stack) > 0 {
			b := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			for _, s := range b.Succs {
				if !set[s] {
					set[s] = true
					stack = append(stack, s)
				}
			}
		}
		reachCache[from] = set
	}
	return set[to]
}

func closureEntry(v ssa.Value) *ssa.Function {
	for i := 0; i < 4 && v != nil; i++ {
		switch t := v.(type) {
		case *ssa.MakeClosure:
			if f, ok := t.Fn.(*ssa.Function); ok {
				return f
			}
			return nil
		case *ssa.Function:
			return t
		case *ssa.MakeInterface:
			v = t.X
		case *ssa.ChangeType:
			v = t.X
		case *ssa.Convert:
			v = t.X
		case *ssa.UnOp:
			// NaiveForm 会把本地闭包变量 spill 到栈槽再加载：追踪唯一一次
			// 写入槽位的闭包值（多次写入则视为不可静态确定）。
			if t.Op != token.MUL {
				return nil
			}
			al, ok := t.X.(*ssa.Alloc)
			if !ok || al.Referrers() == nil {
				return nil
			}
			var only ssa.Value
			n := 0
			for _, r := range *al.Referrers() {
				st, ok := r.(*ssa.Store)
				if !ok || st.Addr != al {
					continue
				}
				only = st.Val
				n++
			}
			if n != 1 {
				return nil
			}
			v = only
		default:
			return nil
		}
	}
	return nil
}

// callCallee 解析调用的静态被调函数：优先 StaticCallee；对于通过函数值
// （闭包）发起的动态调用，若函数值可静态解析为某个已知闭包，则返回它。
// 这让"replyFunc() 这类本地闭包直调"也参与站内跨函数调用边，避免因闭包
// 调用边界缺失而把"闭包内写 → spawn 后子协程读"误判成无序。
// callCallees 解析一次调用的全部候选目标（M8-A：多实现 invoke 返回 may 集）。
func callCallees(c *ssa.CallCommon, invoke map[*ssa.CallCommon][]*ssa.Function) []*ssa.Function {
	if c == nil {
		return nil
	}
	if c.IsInvoke() {
		return invoke[c] // M5 R10c 去虚化；M8-A 多实现
	}
	if f := c.StaticCallee(); f != nil {
		return []*ssa.Function{f}
	}
	if f := closureEntry(c.Value); f != nil {
		return []*ssa.Function{f}
	}
	return nil
}

// callSiteRec 记录"某被调函数在某个站点的一次调用点"。
type callSiteRec struct {
	site int
	in   ssa.Instruction
}

// collectCallSites 汇总站点上下文中的调用点（用于站内跨函数/入口传递边）。
func collectCallSites(funcSites map[*ssa.Function][]int, invoke map[*ssa.CallCommon][]*ssa.Function) map[*ssa.Function][]callSiteRec {
	out := map[*ssa.Function][]callSiteRec{}
	// M9-D：按函数排序迭代，确保 recs 顺序确定（消除 HB 边构建非确定性）。
	fns := make([]*ssa.Function, 0, len(funcSites))
	for fn := range funcSites {
		fns = append(fns, fn)
	}
	sort.Slice(fns, func(i, j int) bool {
		ki, kj := fns[i].RelString(nil), fns[j].RelString(nil)
		if ki != kj {
			return ki < kj
		}
		return fns[i].Pos() < fns[j].Pos()
	})
	for _, fn := range fns {
		ss := funcSites[fn]
		for _, b := range fn.Blocks {
			for _, in := range b.Instrs {
				c, ok := in.(*ssa.Call)
				if !ok {
					continue
				}
				for _, callee := range callCallees(&c.Call, invoke) {
					for _, s := range ss {
						out[callee] = append(out[callee], callSiteRec{s, in})
					}
				}
			}
		}
	}
	return out
}

func buildHB(accesses []*Access, events []*SyncEvent, funcSites map[*ssa.Function][]int, sites []*Site, invoke map[*ssa.CallCommon][]*ssa.Function) *hbGraph {
	g := newHBGraph()
	siteFn := map[int]map[*ssa.Function][]ssa.Instruction{}

	add := func(s int, fn *ssa.Function, in ssa.Instruction) {
		if siteFn[s] == nil {
			siteFn[s] = map[*ssa.Function][]ssa.Instruction{}
		}
		for _, x := range siteFn[s][fn] {
			if x == in {
				g.register(nodeKey(s, in))
				return
			}
		}
		siteFn[s][fn] = append(siteFn[s][fn], in)
		g.register(nodeKey(s, in))
	}
	for _, a := range accesses {
		for _, s := range a.Sites {
			add(s, a.Fn, a.Instr)
		}
	}
	for _, e := range events {
		for _, s := range funcSites[e.Fn] {
			add(s, e.Fn, e.Instr)
		}
	}

	// 指令序号表（同块先后判定）。覆盖所有可达函数，而不只是有访问/事件的
	// 函数：spawn 指令所在函数常常没有直接访问（如空的 worker 包装函数），
	// 缺它的序号会让"调用先于 spawn"这类判定失效。
	order := map[ssa.Instruction]int{}
	for fn := range funcSites {
		for _, b := range fn.Blocks {
			for i, in := range b.Instrs {
				order[in] = i
			}
		}
	}
	for fn := range collectFuncs(siteFn) {
		if _, ok := order[firstInstr(fn)]; ok {
			continue
		}
		for _, b := range fn.Blocks {
			for i, in := range b.Instrs {
				order[in] = i
			}
		}
	}

	// 1. 站内程序序（同函数内）
	for s, fns := range siteFn {
		for _, ins := range fns {
			for i := 0; i < len(ins); i++ {
				for j := 0; j < len(ins); j++ {
					if i == j {
						continue
					}
					if instrBefore(ins[i], ins[j], order) {
						g.addEdge(nodeKey(s, ins[i]), nodeKey(s, ins[j]))
					}
				}
			}
		}
	}

	byCallee := collectCallSites(funcSites, invoke)
	// M9-D：callee 排序迭代，HB 边入图顺序确定（近 maxHBNodes 上限时尤为关键）。
	calleesSorted := make([]*ssa.Function, 0, len(byCallee))
	for callee := range byCallee {
		calleesSorted = append(calleesSorted, callee)
	}
	sort.Slice(calleesSorted, func(i, j int) bool {
		ki, kj := calleesSorted[i].RelString(nil), calleesSorted[j].RelString(nil)
		if ki != kj {
			return ki < kj
		}
		return calleesSorted[i].Pos() < calleesSorted[j].Pos()
	})

	// 指令 → 访问表（R4 每迭代新鲜度判定用）。
	accByInstr := map[ssa.Instruction][]*Access{}
	for _, a := range accesses {
		accByInstr[a.Instr] = append(accByInstr[a.Instr], a)
	}
	// perIterFresh：指令 x 的全部访问根都是"与 spawn 同一自然循环体内
	// 分配、且不逃逸"的对象——每次迭代新建（go1.22+ range 变量、循环内
	// `tmp := v` 拷贝），本迭代的写先于本迭代的 spawn，且子协程只触及
	// 本迭代的对象，跨迭代配对天然是不同对象。此时循环体内的写可以连
	// spawn 边（M5 R4：原先整体跳过造成 bCap/range 变量类误报）。
	perIterFresh := func(x, sp ssa.Instruction) bool {
		as := accByInstr[x]
		if len(as) == 0 {
			return false
		}
		for _, a := range as {
			al, ok := a.Loc.Root.Base.(*ssa.Alloc)
			if !ok || al.Parent() != sp.Block().Parent() {
				return false
			}
			if !inSameLoopBody(al.Block(), sp.Block()) || escapesInstance(al) {
				return false
			}
		}
		return true
	}

	// 2. 站内跨函数调用边（callee 在该站点仅一个调用点时；否则可能假 HB）
	if g.size() <= maxHBNodes {
		for _, callee := range calleesSorted {
			recs := byCallee[callee]
			perSite := map[int][]ssa.Instruction{}
			for _, r := range recs {
				perSite[r.site] = append(perSite[r.site], r.in)
			}
			sitesSorted := make([]int, 0, len(perSite))
			for s := range perSite {
				sitesSorted = append(sitesSorted, s)
			}
			sort.Ints(sitesSorted)
			for _, s := range sitesSorted {
				cs := perSite[s]
				if len(cs) != 1 {
					continue
				}
				c := cs[0]
				caller := c.Block().Parent()
				callerIns := siteFn[s][caller]
				calleeIns := siteFn[s][callee]
				for _, x := range callerIns {
					if instrBefore(x, c, order) {
						for _, y := range calleeIns {
							g.addEdge(nodeKey(s, x), nodeKey(s, y))
						}
					}
				}
				for _, y := range calleeIns {
					for _, z := range callerIns {
						if instrBefore(c, z, order) {
							g.addEdge(nodeKey(s, y), nodeKey(s, z))
						}
					}
				}
			}
		}
	}

	// 包级 init（含全局变量初始化）先于一切运行期代码完成（M5 R3）：
	// init 的所有节点 → 站点 0 入口，站点 0 入口 → 站点 0 的全部非 init 节点。
	// 入口再经 spawn 入口传递边（§3）到达所有子站点，因此 init 写 → 任何
	// goroutine 读都有 HB。旧实现只连 name=="main" 的指令节点，测试包
	// （无 main）与闭包/子协程函数全部漏连，是真实仓库高频误报源。
	if fns, ok := siteFn[0]; ok {
		initNodes := map[string]bool{}
		for fn := range fns {
			if strings.HasPrefix(fn.Name(), "init") {
				for _, in := range fns[fn] {
					initNodes[nodeKey(0, in)] = true
				}
			}
		}
		if len(initNodes) > 0 {
			entry := entryKey(0)
			g.register(entry)
			for _, n := range g.siteNodes(0) {
				if n != entry && !initNodes[n] {
					g.addEdge(entry, n)
				}
			}
			for n := range initNodes {
				g.addEdge(n, entry)
			}
		}
	}

	// 3. spawn 边
	for _, s := range sites {
		var spawnInstr ssa.Instruction
		if s.Go != nil {
			spawnInstr = s.Go
		} else if s.Call != nil {
			spawnInstr = s.Call
		}
		if s.ID == 0 || spawnInstr == nil {
			continue
		}
		g.register(entryKey(s.ID))
		for _, n := range g.siteNodes(s.ID) {
			if n != entryKey(s.ID) {
				g.addEdge(entryKey(s.ID), n)
			}
		}
		fn := spawnInstr.Block().Parent()
		parents := funcSites[fn]
		if len(parents) == 0 {
			parents = []int{0}
		}
		// spawn 若位于循环中，只有"循环外（支配循环头）"的父上下文访问才能
		// 证明先于每一次 spawn；循环体内的访问会在后续迭代再次执行，
		// 不能作为 HB 依据（否则会掩盖"上一迭代 goroutine 与本次迭代写"的竞争）。
		cyclic := inLoop(spawnInstr.Block())
		for _, p := range parents {
			for _, x := range siteFn[p][fn] {
				if !instrBefore(x, spawnInstr, order) {
					continue
				}
				if cyclic && inLoop(x.Block()) && !perIterFresh(x, spawnInstr) {
					continue
				}
				g.addEdge(nodeKey(p, x), entryKey(s.ID))
			}
			// 入口传递（M4-A HB 补全）：父实例的函数入口必然先于其体内任何
			// spawn，因此入口→子站入口恒成立（对循环内的 spawn 也成立，
			// 且不会像"循环体访问"那样引入跨迭代的假偏序）。
			g.addEdge(entryKey(p), entryKey(s.ID))
			// M5 R4b：spawn 在循环内、但 spawn 所在函数是被调用的（闭包/
			// 辅助函数）——调用方在调用点之前、循环之外的访问先于该函数
			// 的每次激活，从而先于其体内每个 spawn 实例。cyclic 跳过只应
			// 作用于"循环体内的访问"，不应吞掉调用方链上的循环外写
			// （cockroach_6181：db 初始化在调用 pauseLookup… 之前）。
			if cyclic {
				for _, r := range byCallee[fn] {
					if r.site != p {
						continue
					}
					ci := r.in
					caller := ci.Block().Parent()
					for _, x := range siteFn[p][caller] {
						if instrBefore(x, ci, order) && !inLoop(x.Block()) {
							g.addEdge(nodeKey(p, x), entryKey(s.ID))
						}
					}
				}
			}
			// spawn 之前完成的调用：被调方在本次调用中执行的事件先于 spawn。
			// 这补上了"闭包内写 → 经本地闭包直调 → 之后才 spawn"的偏序
			// （gost tcpipForwardRequest 的 t.Port 即此类）。只取该被调方在
			// 本站点唯一调用点，避免把别处的调用混进来造成假 HB。
			for _, callee := range calleesSorted {
				if callee == fn {
					continue
				}
				recs := byCallee[callee]
				perSite := map[int]int{}
				for _, r := range recs {
					perSite[r.site]++
				}
				if perSite[p] != 1 {
					continue
				}
				var callIn ssa.Instruction
				for _, r := range recs {
					if r.site == p {
						callIn = r.in
					}
				}
				if callIn == nil || !instrBefore(callIn, spawnInstr, order) {
					continue
				}
				for _, y := range siteFn[p][callee] {
					g.addEdge(nodeKey(p, y), entryKey(s.ID))
				}
			}
		}
	}

	// 4. WaitGroup / channel / Once
	dones := map[string][]*SyncEvent{}
	waits := map[string][]*SyncEvent{}
	sends := map[string][]*SyncEvent{}
	recvs := map[string][]*SyncEvent{}
	closes := map[string][]*SyncEvent{}
	var onceDos []*SyncEvent
	for _, e := range events {
		switch e.Kind {
		case EvWGDone:
			dones[e.Obj] = append(dones[e.Obj], e)
		case EvWGWait:
			waits[e.Obj] = append(waits[e.Obj], e)
		case EvSend:
			sends[e.Obj] = append(sends[e.Obj], e)
		case EvRecv:
			recvs[e.Obj] = append(recvs[e.Obj], e)
		case EvClose:
			closes[e.Obj] = append(closes[e.Obj], e)
		case EvOnceDo:
			onceDos = append(onceDos, e)
		}
	}

	// eventSourceNodes：事件在 HB 图中的源节点。普通事件即其指令节点；
	// defer 事件（M5 R1）实际执行在函数退出时，该函数本次激活内的所有
	// 指令都先于它，因此以函数在该站点的全部节点为源。
	eventSourceNodes := func(e *SyncEvent, s int) []string {
		if !e.Deferred {
			return []string{nodeKey(s, e.Instr)}
		}
		var out []string
		for _, in := range siteFn[s][e.Fn] {
			out = append(out, nodeKey(s, in))
		}
		return out
	}

	for obj, ds := range dones {
		for _, d := range ds {
			for _, w := range waits[obj] {
				for _, sd := range funcSites[d.Fn] {
					for _, sw := range funcSites[w.Fn] {
						wkey := nodeKey(sw, w.Instr)
						for _, src := range eventSourceNodes(d, sd) {
							if src != wkey {
								g.addEdge(src, wkey)
							}
						}
					}
				}
			}
		}
	}

	// errgroup 隐式完成：Group.Wait 返回时该 group 内所有 goroutine 已结束，
	// 因此这些站点内的每个事件都先于 Wait（Go 语义保证，非近似）。
	// 这是 DC-1 的必要配对，否则 errgroup 场景会从"漏报"翻成"误报"。
	for _, s := range sites {
		if s.Group == "" {
			continue
		}
		for _, w := range waits[s.Group] {
			for _, sw := range funcSites[w.Fn] {
				wkey := nodeKey(sw, w.Instr)
				for _, n := range g.siteNodes(s.ID) {
					if n != wkey {
						g.addEdge(n, wkey)
					}
				}
			}
		}
	}

	for obj, ss := range sends {
		if len(ss) != 1 || len(recvs[obj]) != 1 {
			continue // 多方收发无法静态配对，不建边
		}
		for _, sd := range funcSites[ss[0].Fn] {
			for _, sr := range funcSites[recvs[obj][0].Fn] {
				g.addEdge(nodeKey(sd, ss[0].Instr), nodeKey(sr, recvs[obj][0].Instr))
			}
		}
	}

	for obj, cs := range closes {
		if len(cs) != 1 {
			continue
		}
		for _, r := range recvs[obj] {
			for _, sc := range funcSites[cs[0].Fn] {
				for _, sr := range funcSites[r.Fn] {
					rkey := nodeKey(sr, r.Instr)
					for _, src := range eventSourceNodes(cs[0], sc) {
						if src != rkey {
							g.addEdge(src, rkey)
						}
					}
				}
			}
		}
	}

	// Once：Do 回调体只执行一次，且先于**所有** Do 返回（跨站点/跨实例，
	// M5：原先只连同站点，两个并发实例各自 Do 时回调写 vs 另一实例读误报）。
	// 按 (对象, 回调函数) 分组：同一 Once 传不同回调的病态用法不跨组连边。
	type onceKey struct {
		obj   string
		entry *ssa.Function
	}
	onceGroups := map[onceKey][]*SyncEvent{}
	for _, e := range onceDos {
		entry := closureEntry(e.Target)
		if entry == nil {
			continue
		}
		k := onceKey{e.Obj, entry}
		onceGroups[k] = append(onceGroups[k], e)
	}
	for k, es := range onceGroups {
		g.onceBody[k.entry] = true
		var body, rets []string
		for _, e := range es {
			for _, s := range funcSites[e.Fn] {
				for _, y := range siteFn[s][k.entry] {
					body = append(body, nodeKey(s, y))
				}
				rets = append(rets, nodeKey(s, e.Instr))
			}
		}
		for _, a := range body {
			for _, b := range rets {
				g.addEdge(a, b)
			}
		}
	}

	return g
}

// collectFuncs 汇总 siteFn 中出现的函数（建指令序号表用）。
func collectFuncs(siteFn map[int]map[*ssa.Function][]ssa.Instruction) map[*ssa.Function]bool {
	out := map[*ssa.Function]bool{}
	for _, fns := range siteFn {
		for fn := range fns {
			out[fn] = true
		}
	}
	return out
}

// hbCovers 判断访问对 a/b 的所有站点组合是否都被 happens-before 覆盖。
// 只要存在一个"两站点无 HB 关系"的组合，就不能排除竞态。
func hbCovers(a, b *Access, hb *hbGraph) bool {
	if hb == nil {
		return false
	}
	pairs := 0
	for _, sa := range a.Sites {
		for _, sb := range b.Sites {
			if sa == sb {
				continue
			}
			pairs++
			xa, xb := nodeKey(sa, a.Instr), nodeKey(sb, b.Instr)
			if !hb.reaches(xa, xb) && !hb.reaches(xb, xa) {
				return false
			}
		}
	}
	return pairs > 0
}

// firstInstr 返回函数第一个块的第一条指令（用于判断序号表是否已覆盖该函数）。
func firstInstr(fn *ssa.Function) ssa.Instruction {
	if fn == nil || len(fn.Blocks) == 0 || len(fn.Blocks[0].Instrs) == 0 {
		return nil
	}
	return fn.Blocks[0].Instrs[0]
}
