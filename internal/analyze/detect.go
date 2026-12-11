package analyze

import (
	"fmt"
	"go/types"
	"sort"
	"strings"

	"golang.org/x/tools/go/ssa"
)

// P5 判定：
// 同一 Loc 的访问对，至少一写、站点可并行（不同站点视为可能并行）、
// 无有效共同锁保护、且不被 happens-before 覆盖 → 报告。
// 每个根对象至多一条（RacerD 策略）。M3 起按根分组并做字段投影匹配：
// 整体写（Field=""）与其字段访问（".0"…）视为同一内存的重叠访问。
func detect(accesses []*Access, sites []*Site, funcSites map[*ssa.Function][]int, res *resolver, cfg Config, hb *hbGraph) []Issue {
	byRoot := map[*Root][]*Access{}
	for _, a := range accesses {
		byRoot[a.Loc.Root] = append(byRoot[a.Loc.Root], a)
	}

	// 包级全局若只在 init（含全局变量初始化）中写入，运行期即只读：
	// init 先于 main 单线程完成，之后所有 goroutine 的读都不构成竞态。
	// 这是真实仓库里"var m = map{...} 初始化后只读"的高频安全模式。
	initOnly := initOnlyGlobals(accesses)

	skippedFresh := 0
	skippedAct := 0
	ct := newCallTree(res.invokeCallee)
	sr := newSiteResolver(res, funcSites, sites)

	var issues []Issue
	// M9-D：按根 ID 排序迭代，确保 best 选择与抑制谓词求值顺序确定。
	// （报告非确定性的根因是 funcSites 站点切片的 map 迭代序，已在 sites.go
	// 排序修复；此处排序为配对/去重层的确定性兜底。）
	roots := make([]*Root, 0, len(byRoot))
	for rt := range byRoot {
		roots = append(roots, rt)
	}
	sort.Slice(roots, func(i, j int) bool { return roots[i].ID < roots[j].ID })
	for _, rt := range roots {
		group := byRoot[rt]
		if initOnly[rt] {
			continue
		}
		var best *Issue
		// M9-C1 单内核双预设（附录 C）：audit 预设下，启发式抑制不丢弃
		// 候选，而是降级为 low + suppressed_by 保留；precise 预设照旧丢弃。
		// 每根仍至多一条：high/medium 优先，无则取最优 low。零漏报暴露。
		var bestLow *Issue
		demote := func(a, b *Access, sa, sb int, reason string) {
			if !cfg.IsAudit() {
				return
			}
			iss := Issue{
				LocKey:       a.Loc.Key(),
				LocDesc:      res.describe(a.Loc),
				Confidence:   "low",
				Reason:       "疑似竞态，被启发式抑制降级保留（audit 预设，待 soundness 审查）",
				SuppressedBy: reason,
				A:            refOf(a, sa, sites),
				B:            refOf(b, sb, sites),
			}
			if bestLow == nil {
				bestLow = &iss
			}
		}
		for i := 0; i < len(group); i++ {
			// M5 R9：同一条写指令的多个并发实例自配对。嵌套 spawn 场景里
			// "sink = i" 只有一条指令，但它随同一 go 语句的多个实例并发执行，
			// 写-写竞态不依赖第二条访问指令。元素折叠路径（".*"）不自配对：
			// data[i] 各实例下标不同，折叠后无法区分（h26/h27/h32 类 TN）。
			if a := group[i]; a.Kind == Write && !a.Atomic && selfPairable(a.Loc.Field) {
				if iss, ok := selfInstanceRace(a, rt, sites, funcSites, res, hb, ct); ok {
					if best == nil || (best.Confidence != "high" && iss.Confidence == "high") {
						best = &iss
					}
				}
			}
			for j := i + 1; j < len(group); j++ {
				a, b := group[i], group[j]
				if a.Kind == Read && b.Kind == Read {
					continue
				}
				if a.Atomic && b.Atomic {
					continue // 原子-原子同址访问由 runtime 保证顺序，非竞态
				}
				if a.Fn == b.Fn && hb != nil && hb.onceBody[a.Fn] {
					continue // Once 回调体全局只执行一次：同体访问属同一次执行
				}
				if !fieldsOverlap(a.Loc.Root, a.Loc.Field, b.Loc.Field) {
					continue
				}
				sa, sb, parallel := distinctSites(a.Sites, b.Sites)
				if !parallel {
					continue // 同站点且无克隆 → 只能靠循环展开盲区，暂不判
				}
				// 每调用新鲜度（M4-A）：若两个站点是同一条 go 语句的两个不同
				// 执行实例，而根对象是"每实例独立分配且不逃出实例"的，则两个
				// 实例访问的必然是不同对象，不构成竞态。
				if sameSpawnOnly(a.Sites, b.Sites, sites) &&
					freshPerInstance(a.Loc.Root, spawnInstrOf(sites[sa]), funcSites, sites) {
					skippedFresh++
					demote(a, b, sa, sb, "freshPerInstance(M4-A)")
					continue
				}
				// 激活内局部对象（M4-B）：根分配在 F 的某次调用里且不逃逸，
				// 两个访问又都不来自 F 内部 spawn 的子协程 → 二者同在该次调用
				// 的本线程上，程序顺序必然串行（或分属两次不同激活 = 两个对象）。
				if activationLocalSkip(rt, a, b, sites, ct) {
					skippedAct++
					demote(a, b, sa, sb, "activationLocalSkip(M4-B)")
					continue
				}
				// M6 R6-b：站点上下文对象身份护栏——两条访问在各自站点解析到
				// 不相交的具体对象实例（不同测试/不同调用各自 new 的对象）→
				// 必然不是同一内存，抑制跨激活假共享。
				if siteDisjoint(a, b, sa, sb, sr) {
					skippedAct++
					demote(a, b, sa, sb, "siteDisjoint(M6)")
					continue
				}
				// M7 R6-e：绑定站点限制——把访问站点限制到根对象实际能到达
				// 该函数的存活站点（绑定调用方站点 + spawn 站点），剔除库函数
				// 被多测试调用但具体对象只由单个测试传入的跨激活假共享。
				if bindingSiteDisjoint(rt, a, b, sr) {
					skippedAct++
					demote(a, b, sa, sb, "bindingSiteDisjoint(M7)")
					continue
				}
				// 所有站点组合都被 HB 覆盖才排除；任一组合无 HB 关系即保留候选
				if hbCovers(a, b, hb) {
					continue
				}
				if protected(a.Must, b.Must, a.Kind == Write || b.Kind == Write) {
					continue
				}
				conf := "high"
				if len(a.Must) > 0 || len(b.Must) > 0 {
					conf = "medium" // 有锁但无共同保护：可能涉及 M2 的 HB 场景
				}
				reason := "两个 goroutine 站点访问同一内存位置，无共同锁保护"
				if a.Atomic != b.Atomic {
					reason = "原子访问与普通访问混用同一内存（Go 内存模型：混用即竞态）"
				}
				if hasSharedOnly(a.Must, b.Must) && (a.Kind == Write || b.Kind == Write) {
					reason = "写访问仅受 RLock（共享锁）保护，读锁不互斥写"
					conf = "high"
				}
				iss := Issue{
					LocKey:     a.Loc.Key(),
					LocDesc:    res.describe(a.Loc),
					Confidence: conf,
					Reason:     reason,
					A:          refOf(a, sa, sites),
					B:          refOf(b, sb, sites),
				}
				if best == nil || (best.Confidence != "high" && conf == "high") {
					best = &iss
				}
			}
		}
		if best != nil {
			issues = append(issues, *best)
		} else if bestLow != nil {
			issues = append(issues, *bestLow)
		}
	}
	_ = skippedFresh
	_ = skippedAct
	return dedupeIssues(issues)
}

// dedupeIssues 按源码配对去重（M5 R7）：同一对 (A 位置+读写, B 位置+读写)
// 只报一条。同一指令可能经别名解析落到多个抽象根（gomock 生成代码里
// 每个 &Mock{} 字面量一个根），按根去重会把同一行重复报几十次。
// 保留置信度更高的一条；输出按位置排序保证确定性。
func dedupeIssues(issues []Issue) []Issue {
	key := func(iss Issue) [2]string {
		a := iss.A.Pos + "|" + iss.A.Kind
		b := iss.B.Pos + "|" + iss.B.Kind
		if a > b {
			a, b = b, a
		}
		return [2]string{a, b}
	}
	seen := map[[2]string]int{}
	out := make([]Issue, 0, len(issues))
	rank := func(c string) int {
		switch c {
		case "high":
			return 3
		case "medium":
			return 2
		case "low":
			return 1
		}
		return 0
	}
	for _, iss := range issues {
		k := key(iss)
		if i, ok := seen[k]; ok {
			if rank(iss.Confidence) > rank(out[i].Confidence) {
				out[i] = iss
			}
			continue
		}
		seen[k] = len(out)
		out = append(out, iss)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].A.Pos != out[j].A.Pos {
			return out[i].A.Pos < out[j].A.Pos
		}
		if out[i].B.Pos != out[j].B.Pos {
			return out[i].B.Pos < out[j].B.Pos
		}
		return out[i].LocDesc < out[j].LocDesc
	})
	return out
}

// selfPairable：元素折叠（".*"，slice/map 元素）以外的路径才可自配对。
// 指针解引用 "~" 与结构体字段链允许：每实例新鲜/激活内规则会兜住 per-instance 对象。
func selfPairable(field string) bool {
	return !strings.Contains(field, "*")
}

// selfInstanceRace 检查一条写访问在"同一 spawn 指令的两个并发实例"上是否构成
// 写-写竞态（M5 R9）。跳过条件与跨指令配对一致：每实例新鲜、激活内局部、
// HB 覆盖、共同锁保护。
func selfInstanceRace(a *Access, rt *Root, sites []*Site, funcSites map[*ssa.Function][]int,
	res *resolver, hb *hbGraph, ct *callTree) (Issue, bool) {
	if hb != nil && hb.onceBody[a.Fn] {
		return Issue{}, false // Once 回调体只执行一次，无跨实例自竞争
	}
	for _, sa := range a.Sites {
		for _, sb := range a.Sites {
			if sa >= sb || !sameSpawnInstances(sites, sa, sb) {
				continue
			}
			// 同激活初始化写：根 Alloc 就在本访问所在函数内、且先于本指令
			// 执行（支配/同块在前），地址解析唯一——两个实例执行同一条写
			// 指令时各自写的是本次激活新建的对象，即使对象随后逃逸也成立
			// （逃逸影响的是"别的协程访问同一对象"，不是实例间初始化写）。
			if al, ok := rt.Base.(*ssa.Alloc); ok && al.Parent() == a.Fn &&
				singletonAddr(a, res) &&
				(al.Block() == a.Instr.Block() || dominates(al.Block(), a.Instr.Block())) {
				continue
			}
			if freshPerInstance(rt, spawnInstrOf(sites[sa]), funcSites, sites) {
				continue
			}
			if activationLocalSkip(rt, a, a, sites, ct) {
				continue
			}
			if hb != nil {
				xa, xb := nodeKey(sa, a.Instr), nodeKey(sb, a.Instr)
				if hb.reaches(xa, xb) || hb.reaches(xb, xa) {
					continue
				}
			}
			if protected(a.Must, a.Must, true) {
				continue
			}
			conf := "high"
			if len(a.Must) > 0 {
				conf = "medium"
			}
			return Issue{
				LocKey:     a.Loc.Key(),
				LocDesc:    res.describe(a.Loc),
				Confidence: conf,
				Reason:     "同一 spawn 站点的多个并发实例写同一内存，无共同锁/同步",
				A:          refOf(a, sa, sites),
				B:          refOf(a, sb, sites),
			}, true
		}
	}
	return Issue{}, false
}

// singletonAddr：访问地址的根解析唯一（无 may-alias 并集），
// 保证"同激活初始化写"规则不会把经 phi/参数混入的共享对象一并吞掉。
func singletonAddr(a *Access, res *resolver) bool {
	switch v := a.Instr.(type) {
	case *ssa.Store:
		return len(res.resolve(v.Addr)) == 1
	case *ssa.UnOp:
		return len(res.resolve(v.X)) == 1
	}
	return false
}

// initOnlyGlobals 返回"仅在全局初始化/init 中写入"的全局根集合。
// 这些对象在运行期只读，任何读访问都不与初始化写构成竞态。
func initOnlyGlobals(accesses []*Access) map[*Root]bool {
	writes := map[*Root][]*Access{}
	for _, a := range accesses {
		if a.Kind == Write {
			writes[a.Loc.Root] = append(writes[a.Loc.Root], a)
		}
	}
	out := map[*Root]bool{}
	for rt, ws := range writes {
		if _, ok := rt.Base.(*ssa.Global); !ok {
			continue
		}
		allInit := true
		for _, w := range ws {
			if !isInitFn(w.Fn) {
				allInit = false
				break
			}
		}
		if allInit {
			out[rt] = true
		}
	}
	return out
}

// isInitFn 判断函数是否为包级 init / 全局初始化器（SSA 中均命名为 init）。
func isInitFn(fn *ssa.Function) bool {
	if fn == nil {
		return false
	}
	n := fn.Name()
	return n == "init" || strings.HasPrefix(n, "init#")
}

// fieldsOverlap 判断两条字段路径是否可能指向同一内存（结构体字段投影）。
// ".0" 与 ".0.1" 重叠；".0" 与 ".1" 不重叠。含通配（".*"）或解引用（"~"）
// 的路径只做精确匹配。
//
// 整体（""）与字段路径的重叠仅对"值类型结构体/数组"成立：此时 "" 是整个
// 结构体内存，".0" 是其字段，二者真实重叠（如 range 变量整体赋值 vs 字段读）。
// 若根是指针/slice/map，"" 指的是指针单元/slice header 本身，而 ".0" 经解析
// 指向被指物字段，二者是不同内存，不能判为重叠（否则会把"读指针 i"与
// "写 i.resetChan"误配成竞态，kubernetes#6632 即此类）。
func fieldsOverlap(rt *Root, p, q string) bool {
	if p == q {
		return true
	}
	if strings.ContainsAny(p, "*~") || strings.ContainsAny(q, "*~") {
		return false
	}
	if p == "" || q == "" {
		if !structValueRoot(rt) {
			return false
		}
	}
	ps, qs := splitField(p), splitField(q)
	n := len(ps)
	if len(qs) < n {
		n = len(qs)
	}
	for i := 0; i < n; i++ {
		if ps[i] != qs[i] {
			return false
		}
	}
	return true
}

// structValueRoot 判断根对象是否为值类型结构体/数组（而非指针/slice/map 等）。
// Alloc.Type() 恒为指针，需先解引用一层：*Struct → 值结构体（整体与字段重叠）；
// **Struct（指针单元）→ 仍是指针（整体读的是指针本身，不与被指物字段重叠）。
func structValueRoot(rt *Root) bool {
	if rt == nil || rt.Typ == nil {
		return false
	}
	switch derefElem(rt.Typ).Underlying().(type) {
	case *types.Struct, *types.Array:
		return true
	}
	return false
}

func splitField(f string) []string {
	if f == "" {
		return nil
	}
	return strings.Split(strings.TrimPrefix(f, "."), ".")
}

func distinctSites(as, bs []int) (int, int, bool) {
	for _, x := range as {
		for _, y := range bs {
			if x != y {
				return x, y, true
			}
		}
	}
	return 0, 0, false
}

func containsSite(ss []int, s int) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

// inLoop 判断块是否处于循环中。
// M9-B4 修复：旧实现沿 Idom 链找"支配者发出的回边"，对 C 风格
// for（回边来自 incr 块，incr 不在循环体的支配者链上）漏判 →
// 循环内 spawn 不建克隆站点，同 go 语句多激活竞态整体漏报
//（k8s_82550 探针：sites=2 无克隆）。改为标准自然环计算：
// 回边 n→s（s 支配 n）的自然环 = {s} ∪ 不经 s 可达 n 的块集合。
// 单线程分析，按函数缓存。
var loopBlocksCache = map[*ssa.Function]map[*ssa.BasicBlock]bool{}

func inLoop(b *ssa.BasicBlock) bool {
	fn := b.Parent()
	m, ok := loopBlocksCache[fn]
	if !ok {
		m = computeLoopBlocks(fn)
		loopBlocksCache[fn] = m
	}
	return m[b]
}

func computeLoopBlocks(fn *ssa.Function) map[*ssa.BasicBlock]bool {
	dominates := func(s, n *ssa.BasicBlock) bool {
		for x := n; x != nil; x = x.Idom() {
			if x == s {
				return true
			}
		}
		return false
	}
	inL := map[*ssa.BasicBlock]bool{}
	for _, n := range fn.Blocks {
		for _, s := range n.Succs {
			if !dominates(s, n) {
				continue // 非回边
			}
			loop := map[*ssa.BasicBlock]bool{s: true}
			stack := []*ssa.BasicBlock{}
			if !loop[n] {
				loop[n] = true
				stack = append(stack, n)
			}
			for len(stack) > 0 {
				x := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				for _, p := range x.Preds {
					if !loop[p] {
						loop[p] = true
						stack = append(stack, p)
					}
				}
			}
			for x := range loop {
				inL[x] = true
			}
		}
	}
	return inL
}

// protected 判断共同锁是否足以保护该访问对：
// 同一把锁（同键）即互斥临界区——含写访问时只要有一方 Exclusive 持有
// （Lock vs RLock 也互斥），双方都 Shared 且有写才不构成保护；
// 读-读对任意共同持有都有效（M5 R2：原规则要求双方 Exclusive，
// 把"写者 Lock + 读者 RLock"的正确同步误判为无保护）。
func protected(a, b LockSet, hasWrite bool) bool {
	for k, ma := range a {
		if mb, ok := b[k]; ok {
			if !hasWrite {
				return true
			}
			if ma == Exclusive || mb == Exclusive {
				return true
			}
		}
	}
	return false
}

func hasSharedOnly(a, b LockSet) bool {
	for k, ma := range a {
		if mb, ok := b[k]; ok && ma == Shared && mb == Shared {
			return true
		}
	}
	return false
}

func refOf(a *Access, site int, sites []*Site) AccessRef {
	spawn := "-"
	if site > 0 && site < len(sites) {
		spawn = fmt.Sprintf("%s:%d", sites[site].Pos.Filename, sites[site].Pos.Line)
	}
	return AccessRef{
		Pos:   fmt.Sprintf("%s:%d:%d", a.Pos.Filename, a.Pos.Line, a.Pos.Column),
		Kind:  a.Kind.String(),
		Site:  site,
		Spawn: spawn,
	}
}
