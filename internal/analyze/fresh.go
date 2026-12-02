package analyze

import (
	"golang.org/x/tools/go/ssa"
)

// M4-A 每调用（每迭代）新鲜度
//
// 问题（M3 已知 D3 残留）：循环内 spawn 的站点被展开成 原始站点 + 克隆站点
// 两个实例。若被 spawn 的函数体里分配的对象是"每次调用独立"的（栈/堆上新建，
// 不跨实例传递），两个实例的访问其实指的是两个不同对象，跨实例配对是结构性
// 误报（gost ssh.go 的 ln / t 即此类）。
//
// 判定：一对访问 a@sa、b@sb，若
//  1. sa、sb 是同一个 go 语句的两个不同执行实例（同一 spawn 指令，且 sa≠sb；
//     克隆站点与其原始站点天然是两个实例）；
//  2. 根对象 r 由 *ssa.Alloc 分配，且该分配只在"单实例动态范围"内执行——
//     分配所在函数 F 的全部运行站点都由同一条 spawn 指令创建（F 只在该 go
//     语句的子协程里跑），或分配点位于该 spawn 所在的自然循环体内；
//  3. 该对象的地址没有逃出实例（未 send 到 channel、未写入 map、未存进
//     本对象以外的内存）；
// 则两个实例访问到的必然是两个不同分配，不构成竞态，可安全丢弃该候选。
//
// 边界（文档化）：若对象经普通函数调用被写入全局/跨实例共享容器，本规则无法
// 察觉（依赖 resolver 的实例不敏感归因，实际报告仍会落在共享容器根上）。
// 同一实例内部的 parent↔child 竞争不受影响：那种配对的 sa/sb 不是同一 spawn
// 的两个实例，规则不生效。

// spawnInstrOf 返回站点对应的 go 语句（库中介 spawn 为其调用指令）。
func spawnInstrOf(s *Site) ssa.Instruction {
	if s == nil {
		return nil
	}
	if s.Go != nil {
		return s.Go
	}
	if s.Call != nil {
		return s.Call
	}
	return nil
}

// sameSpawnInstances 判断 a、b 是否为同一条 spawn 指令的两个不同执行实例。
func sameSpawnInstances(sites []*Site, a, b int) bool {
	if a == b || a < 0 || b < 0 || a >= len(sites) || b >= len(sites) {
		return false
	}
	sa, sb := sites[a], sites[b]
	if sa.CloneOf == b || sb.CloneOf == a {
		return true
	}
	ia, ib := spawnInstrOf(sa), spawnInstrOf(sb)
	return ia != nil && ia == ib
}

// sameSpawnOnly 判断两个访问的全部站点组合是否都落在"同一条 spawn 指令的
// 不同实例"上（只有这样，每实例新鲜度才可整对丢弃）。
func sameSpawnOnly(as, bs []int, sites []*Site) bool {
	n := 0
	for _, x := range as {
		for _, y := range bs {
			if x == y {
				continue
			}
			if !sameSpawnInstances(sites, x, y) {
				return false
			}
			n++
		}
	}
	return n > 0
}

// freshPerInstance 判断根 r 相对于 spawn 指令 sp 是"每实例新鲜"的。
func freshPerInstance(rt *Root, sp ssa.Instruction, funcSites map[*ssa.Function][]int, sites []*Site) bool {
	if rt == nil || sp == nil {
		return false
	}
	al, ok := rt.Base.(*ssa.Alloc)
	if !ok {
		return false
	}
	if sp.Block() == nil {
		return false
	}
	fn := sp.Block().Parent()
	if fn == nil || al.Parent() == nil {
		return false
	}
	if escapesInstance(al) {
		return false
	}
	// 情形 L：分配点就在 spawn 所在的自然循环体内（每迭代新建）。
	if al.Parent() == fn && inSameLoopBody(al.Block(), sp.Block()) {
		return true
	}
	// 情形 F：分配所在函数只在该 spawn 的子协程实例里运行。
	ss := funcSites[al.Parent()]
	if len(ss) == 0 {
		return false
	}
	for _, s := range ss {
		if spawnInstrOf(sites[s]) != sp {
			return false
		}
	}
	return true
}

// escapesInstance 判断对象的地址是否逃出"单实例动态范围"：
// 发到 channel、写入 map、或存入本对象以外的内存，均视为逃逸（保守放弃）。
func escapesInstance(al *ssa.Alloc) bool {
	seen := map[ssa.Value]bool{}
	family := map[ssa.Value]bool{al: true}
	queue := []ssa.Value{al}
	for len(queue) > 0 {
		v := queue[0]
		queue = queue[1:]
		if seen[v] {
			continue
		}
		seen[v] = true
		refs := v.Referrers()
		if refs == nil {
			continue
		}
		for _, r := range *refs {
			switch x := r.(type) {
			case *ssa.FieldAddr:
				family[x] = true
				queue = append(queue, x)
			case *ssa.IndexAddr:
				family[x] = true
				queue = append(queue, x)
			case *ssa.Slice:
				family[x] = true
				queue = append(queue, x)
			case *ssa.ChangeType:
				family[x] = true
				queue = append(queue, x)
			case *ssa.Convert:
				family[x] = true
				queue = append(queue, x)
			case *ssa.Store:
				if x.Val == v && !family[x.Addr] {
					return true // 地址写入本对象以外的内存
				}
			case *ssa.Send:
				if x.X == v {
					return true
				}
			case *ssa.MapUpdate:
				if x.Key == v || x.Value == v {
					return true
				}
			}
		}
	}
	return false
}

// inSameLoopBody 判断 x 与 y 是否落在同一个自然循环体内（y 为循环内的指令块）。
func inSameLoopBody(x, y *ssa.BasicBlock) bool {
	if x == nil || y == nil || x.Parent() != y.Parent() {
		return false
	}
	fn := y.Parent()
	for _, b := range fn.Blocks {
		if !isLoopHeader(b) {
			continue
		}
		if !dominates(b, y) {
			continue
		}
		if b == x || inNaturalLoop(b, x) {
			return true
		}
	}
	return false
}

// isLoopHeader 判断块是否为循环头：存在回边 x→b（b 支配 x）。
func isLoopHeader(b *ssa.BasicBlock) bool {
	for _, x := range b.Preds {
		if dominates(b, x) {
			return true
		}
	}
	return false
}

func dominates(d, b *ssa.BasicBlock) bool {
	for x := b; x != nil; x = x.Idom() {
		if x == d {
			return true
		}
	}
	return false
}

// inNaturalLoop 判断块 x 是否在循环头 h 的自然循环体内：
// h 本身，或能在不经过 h 的情况下到达某条回边源点的块。
func inNaturalLoop(h, x *ssa.BasicBlock) bool {
	if h == nil || x == nil {
		return false
	}
	if x == h {
		return true
	}
	// 回边源点：后继含 h、且被 h 支配（h → b 的边是回边）。
	var sources []*ssa.BasicBlock
	for _, b := range h.Parent().Blocks {
		if !dominates(h, b) {
			continue
		}
		for _, s := range b.Succs {
			if s == h {
				sources = append(sources, b)
				break
			}
		}
	}
	// 反向可达：从回边源点沿前驱回溯，保持在 h 支配的区域内，遇到 h 即止。
	visited := map[*ssa.BasicBlock]bool{}
	queue := append([]*ssa.BasicBlock(nil), sources...)
	for _, b := range sources {
		visited[b] = true
	}
	for len(queue) > 0 {
		b := queue[0]
		queue = queue[1:]
		if b == x {
			return true
		}
		for _, p := range b.Preds {
			if p == nil || p == h || visited[p] {
				continue
			}
			if !dominates(h, p) {
				continue
			}
			visited[p] = true
			queue = append(queue, p)
		}
	}
	return false
}

// M4-B 激活内局部对象（activation-local）
//
// 若根 r 由 F 中的 *ssa.Alloc 分配且地址没有逃出该次调用，则 r 的生命周期落在
// F 的**一次激活**（activation）之内：它只可能被 F 本身、F 的同步被调函数，
// 或 F 内部 spawn 出来的子协程访问。由此推出：
//   - 两个访问若都跑在"F 的一次激活的本线程"里（F 及其同步被调），它们必然由
//     程序顺序串行，不可能并发；
//   - 而若两个访问分别被归因到 F 的两次不同激活（例如同一个 go 语句的原始站点
//     与克隆站点），它们指的其实是两个不同分配，也不构成竞态。
// 因此：只有当至少一方来自"F 内部 spawn 的子协程"时，才存在同激活内的真并发，
// 需要继续走 HB / 锁判定；否则该配对可直接丢弃。
//
// 这条规则正是 gost 里 node / lastNode / complit 系列结构性误报的成因：对象的
// 分配点在 chain.getConn、listenLoop 之类函数里，但站点模型把它们的多次激活
// 并成一集，于是"同一次调用里的写→读"被误配成"两次并行调用"。
//
// 边界（文档化）：defer、runtime 回调、以及对象经同步调用被塞进全局容器（
// escapesInstance 检测不到的间接逃逸）不在本规则覆盖内，仍依赖保守判定。

// callTree 惰性计算"函数 f 的同步调用子树"（只经普通调用，不含 go/defer）。
type callTree struct {
	memo   map[*ssa.Function]map[*ssa.Function]bool
	invoke map[*ssa.CallCommon]*ssa.Function
}

func newCallTree(invoke map[*ssa.CallCommon]*ssa.Function) *callTree {
	return &callTree{memo: map[*ssa.Function]map[*ssa.Function]bool{}, invoke: invoke}
}

func (c *callTree) reach(f *ssa.Function) map[*ssa.Function]bool {
	if f == nil {
		return nil
	}
	if r, ok := c.memo[f]; ok {
		return r
	}
	r := map[*ssa.Function]bool{f: true}
	c.memo[f] = r // 先占位，避免递归环导致栈溢出
	queue := []*ssa.Function{f}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		kids := append([]*ssa.Function{}, cur.AnonFuncs...)
		for _, b := range cur.Blocks {
			for _, in := range b.Instrs {
				call, ok := in.(*ssa.Call)
				if !ok {
					continue
				}
				if callee := callCallee(&call.Call, c.invoke); callee != nil {
					kids = append(kids, callee)
				}
			}
		}
		for _, k := range kids {
			if k == nil || r[k] {
				continue
			}
			r[k] = true
			if _, done := c.memo[k]; !done {
				queue = append(queue, k)
			}
		}
	}
	return r
}

// insideActivation 判断站点 s 是否是 F（或其同步调用子树中的函数）内部 spawn 出来的。
func (c *callTree) insideActivation(s int, f *ssa.Function, sites []*Site) bool {
	if s < 0 || s >= len(sites) || f == nil {
		return false
	}
	sp := spawnInstrOf(sites[s])
	if sp == nil {
		return false
	}
	blk := sp.Block()
	if blk == nil {
		return false
	}
	return c.reach(f)[blk.Parent()]
}

// activationLocalSkip 判断一对访问是否因"根是 F 的激活内局部对象"而必然串行。
func activationLocalSkip(rt *Root, a, b *Access, sites []*Site, ct *callTree) bool {
	al, ok := rt.Base.(*ssa.Alloc)
	if !ok || al == nil {
		return false
	}
	f := al.Parent()
	if f == nil {
		return false
	}
	// M6 R6-a：两条访问都直接写在 F 自身体内（a.Fn==b.Fn==F）时，它们各自
	// 运行在 F 的一次独立激活里，触碰的是该次激活自己的局部实例——即便该
	// 局部量逃逸到共享存储，逃逸别名上的访问是另一条指令/另一个函数，构成
	// 别的配对。因此"同函数直接访问 + 不同站点"无需逃逸豁免即可判不同对象。
	sameFDirect := a.Fn == f && b.Fn == f
	if !sameFDirect && escapesInstance(al) {
		return false
	}
	for _, s := range a.Sites {
		if ct.insideActivation(s, f, sites) {
			return false
		}
	}
	for _, s := range b.Sites {
		if ct.insideActivation(s, f, sites) {
			return false
		}
	}
	return true
}
