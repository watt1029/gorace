package analyze

import (
	"go/token"
	"strconv"

	"golang.org/x/tools/go/ssa"
)

// M6 R6-b：站点上下文敏感的对象身份解析（仅用于判定阶段的配对护栏，
// 不改动主流水线的根/锁键，避免 HB/lockset 键失配回归）。
//
// 核心思想：一个 Alloc 在不同 goroutine 激活里创建的是不同对象实例。
// resolveAt(v, s) 把值 v 在站点 s 的激活里解析到"带创建站点标签"的对象
// 身份（posID@site）。形参/自由变量按"与 s 相容的调用点"过滤绑定链，
// 从而 testA 的 receiver 解析到 testA 的对象、testB 的解析到 testB 的对象。
// 两条访问若解析到不相交的具体对象身份，则必然不是同一内存 → 抑制配对。
//
// 健全性：全局对象不带标签（跨站点共享）；无法具体化的值（不透明 Call 结果、
// 未标签 Alloc）返回 nil/无标签键，护栏据此保守不抑制。父→子共享经绑定链
// 回溯到同一创建站点，标签一致，真竞态保留。

type ctxBind struct {
	caller *ssa.Function
	arg    ssa.Value
}

type siteResolver struct {
	res       *resolver
	funcSites map[*ssa.Function][]int
	sites     []*Site
	paramCtx  map[*ssa.Parameter][]ctxBind
	freeCtx   map[*ssa.FreeVar][]ctxBind
	parent    map[int]int // 站点 → 父激活站点（-1 表示不明）
	memo      map[siteKey][]string
	visiting  map[siteKey]bool
}

type siteKey struct {
	v ssa.Value
	s int
}

func newSiteResolver(res *resolver, funcSites map[*ssa.Function][]int, sites []*Site) *siteResolver {
	sr := &siteResolver{
		res: res, funcSites: funcSites, sites: sites,
		paramCtx: map[*ssa.Parameter][]ctxBind{},
		freeCtx:  map[*ssa.FreeVar][]ctxBind{},
		parent:   map[int]int{},
		memo:     map[siteKey][]string{},
		visiting: map[siteKey]bool{},
	}
	for _, fn := range sortedFuncs(res.allFuncs) {
		for _, b := range fn.Blocks {
			for _, in := range b.Instrs {
				switch v := in.(type) {
				case *ssa.Call:
					sr.bindCtx(&v.Call, fn)
				case *ssa.Go:
					sr.bindCtx(&v.Call, fn)
				case *ssa.Defer:
					sr.bindCtx(&v.Call, fn)
				case *ssa.MakeClosure:
					if cf, ok := v.Fn.(*ssa.Function); ok {
						for i, fv := range cf.FreeVars {
							if i < len(v.Bindings) {
								sr.freeCtx[fv] = append(sr.freeCtx[fv], ctxBind{fn, v.Bindings[i]})
							}
						}
					}
				}
			}
		}
	}
	for _, s := range sites {
		sr.parent[s.ID] = -1
		if s.ID == 0 {
			continue
		}
		sp := spawnInstrOf(s)
		if sp == nil || sp.Block() == nil {
			continue
		}
		ps := funcSites[sp.Block().Parent()]
		if len(ps) == 1 {
			sr.parent[s.ID] = ps[0]
		}
	}
	return sr
}

func (sr *siteResolver) bindCtx(c *ssa.CallCommon, caller *ssa.Function) {
	if c.IsInvoke() {
		// M8-A：多实现时绑定到全部候选（may union）
		for _, f := range sr.res.invokeCallee[c] {
			if len(f.Params) == 0 {
				continue
			}
			sr.paramCtx[f.Params[0]] = append(sr.paramCtx[f.Params[0]], ctxBind{caller, c.Value})
			for i, p := range f.Params[1:] {
				if i < len(c.Args) {
					sr.paramCtx[p] = append(sr.paramCtx[p], ctxBind{caller, c.Args[i]})
				}
			}
		}
		return
	}
	f := c.StaticCallee()
	if f == nil {
		return
	}
	for i, p := range f.Params {
		if i < len(c.Args) {
			sr.paramCtx[p] = append(sr.paramCtx[p], ctxBind{caller, c.Args[i]})
		}
	}
}

func (sr *siteResolver) hasSite(fn *ssa.Function, s int) bool {
	for _, x := range sr.funcSites[fn] {
		if x == s {
			return true
		}
	}
	return false
}

// resolveParamAt 按与站点 s 相容的调用点过滤形参绑定链。
func (sr *siteResolver) resolveParamAt(p *ssa.Parameter, s int) []string {
	var out []string
	seen := map[string]bool{}
	ps := sr.parent[s]
	for _, cb := range sr.paramCtx[p] {
		var keys []string
		switch {
		case sr.hasSite(cb.caller, s):
			keys = sr.resolveAt(cb.arg, s)
		case ps >= 0 && sr.hasSite(cb.caller, ps):
			keys = sr.resolveAt(cb.arg, ps)
		}
		for _, key := range keys {
			if !seen[key] {
				seen[key] = true
				out = append(out, key)
			}
		}
	}
	return out
}

// resolveAt 返回值 v 在站点 s 激活里的具体对象身份键集合。
// 带 "@" 的键 = 某 Alloc 在特定创建站点的实例；无 "@" = 全局共享对象。
// 返回 nil 表示无法具体化（护栏保守不抑制）。
func (sr *siteResolver) resolveAt(v ssa.Value, s int) []string {
	if v == nil {
		return nil
	}
	k := siteKey{v, s}
	if r, ok := sr.memo[k]; ok {
		return r
	}
	if sr.visiting[k] {
		return nil // 环：截断（保守）
	}
	sr.visiting[k] = true
	r := sr.resolveAtInner(v, s)
	delete(sr.visiting, k)
	sr.memo[k] = r
	return r
}

func (sr *siteResolver) unionAt(vs []ssa.Value, s int) []string {
	var out []string
	seen := map[string]bool{}
	for _, v := range vs {
		for _, key := range sr.resolveAt(v, s) {
			if !seen[key] {
				seen[key] = true
				out = append(out, key)
			}
		}
	}
	return out
}

func (sr *siteResolver) resolveAtInner(v ssa.Value, s int) []string {
	switch x := v.(type) {
	case *ssa.Alloc:
		f := x.Parent()
		if f != nil && sr.hasSite(f, s) {
			return []string{sr.res.posID(x) + "@" + strconv.Itoa(s)}
		}
		return nil // 创建站点不明 → 保守
	case *ssa.Global:
		id := x.Name()
		if x.Pkg != nil {
			id = x.Pkg.Pkg.Path() + "." + x.Name()
		}
		return []string{"G:" + id} // 全局共享，无站点标签
	case *ssa.Parameter:
		return sr.resolveParamAt(x, s)
	case *ssa.FreeVar:
		var out []string
		seen := map[string]bool{}
		add := func(keys []string) {
			for _, key := range keys {
				if !seen[key] {
					seen[key] = true
					out = append(out, key)
				}
			}
		}
		ps := sr.parent[s]
		for _, cb := range sr.freeCtx[x] {
			switch {
			case sr.hasSite(cb.caller, s):
				add(sr.resolveAt(cb.arg, s))
			case ps >= 0 && sr.hasSite(cb.caller, ps):
				add(sr.resolveAt(cb.arg, ps))
			}
		}
		return out
	case *ssa.UnOp:
		if x.Op == token.MUL {
			// 指针加载：必须穿透 spill cell / 形参 cell 转发到实参指向物，
			// 否则把"每次激活独立的槽位"误当对象身份，会把共享对象按站点
			// 拆开（kernel 03 / h29 回归根因）。与 roots.go 的转发口径一致。
			if a, ok := x.X.(*ssa.Alloc); ok {
				if p, ok := sr.res.paramCell(a); ok && pointerLike(p.Type()) {
					return sr.resolveParamAt(p, s)
				}
				if refs := a.Referrers(); refs != nil {
					var vals []ssa.Value
					allFlow := true
					for _, rr := range *refs {
						if st, ok := rr.(*ssa.Store); ok && st.Addr == a {
							vals = append(vals, st.Val)
							if !isFlowValue(st.Val) {
								allFlow = false
							}
						}
					}
					if len(vals) > 0 && (allFlow || sentCell(a)) {
						return sr.unionAt(vals, s)
					}
				}
				return sr.resolveAt(a, s)
			}
			base := sr.resolveAt(x.X, s)
			out := make([]string, 0, len(base))
			for _, b := range base {
				out = append(out, b+"~")
			}
			return out
		}
		return nil
	case *ssa.FieldAddr:
		base := sr.resolveAt(x.X, s)
		out := make([]string, 0, len(base))
		for _, b := range base {
			out = append(out, b+"."+strconv.Itoa(x.Field))
		}
		return out
	case *ssa.IndexAddr:
		base := sr.resolveAt(x.X, s)
		out := make([]string, 0, len(base))
		for _, b := range base {
			out = append(out, b+".*")
		}
		return out
	case *ssa.MakeInterface:
		return sr.resolveAt(x.X, s)
	case *ssa.ChangeType:
		return sr.resolveAt(x.X, s)
	case *ssa.Convert:
		return sr.resolveAt(x.X, s)
	case *ssa.TypeAssert:
		return sr.resolveAt(x.X, s)
	case *ssa.Slice:
		return sr.resolveAt(x.X, s)
	case *ssa.Phi:
		return sr.unionAt(x.Edges, s)
	case *ssa.Call:
		// 有限回传：跟随静态被调的 return 值（构造器 &T{} 模式），把不透明
		// Call 结果具体化到构造器内的 Alloc，按其运行站点标签区分各测试实例。
		f := x.Call.StaticCallee()
		if f == nil || x.Call.IsInvoke() {
			return nil
		}
		var rets []ssa.Value
		for _, b := range f.Blocks {
			for _, in := range b.Instrs {
				if rt, ok := in.(*ssa.Return); ok && len(rt.Results) > 0 {
					rets = append(rets, rt.Results[0])
				}
			}
		}
		if len(rets) == 0 {
			return nil
		}
		return sr.unionAt(rets, s)
	}
	return nil
}

// addrOf 提取访问指令的目标地址值（与 access.go 的提取口径一致）。
func addrOf(in ssa.Instruction) ssa.Value {
	switch v := in.(type) {
	case *ssa.Store:
		return v.Addr
	case *ssa.UnOp:
		if v.Op == token.MUL {
			return v.X
		}
	case *ssa.MapUpdate:
		return v.Map
	case *ssa.Lookup:
		return v.X
	case *ssa.Call:
		if !v.Call.IsInvoke() && len(v.Call.Args) > 0 {
			return v.Call.Args[0]
		}
	}
	return nil
}

// siteDisjoint 判断 a@sa 与 b@sb 是否解析到不相交的具体对象实例。
// 仅当两侧都能完全具体化（每个身份键都带创建站点标签 "@"）且键集不相交时
// 才抑制；任一侧含全局/不透明身份则保守保留。
func siteDisjoint(a, b *Access, sa, sb int, sr *siteResolver) bool {
	ra := sr.resolveAt(addrOf(a.Instr), sa)
	rb := sr.resolveAt(addrOf(b.Instr), sb)
	if len(ra) == 0 || len(rb) == 0 {
		return false
	}
	for _, k := range ra {
		if !containsAt(k) {
			return false
		}
	}
	for _, k := range rb {
		if !containsAt(k) {
			return false
		}
	}
	// 只比较根对象身份（创建站点实例），忽略字段路径：同一实例的整体访问
	// 与字段访问重叠（fieldsOverlap），不是不同对象。
	set := map[string]bool{}
	for _, k := range ra {
		set[rootIdentity(k)] = true
	}
	for _, k := range rb {
		if set[rootIdentity(k)] {
			return false
		}
	}
	return true
}

// rootIdentity 截取键中"posID@创建站点"部分，去掉其后的字段路径（.N/.* /~）。
func rootIdentity(k string) string {
	for i := 0; i < len(k); i++ {
		if k[i] == '@' {
			j := i + 1
			for j < len(k) && k[j] >= '0' && k[j] <= '9' {
				j++
			}
			return k[:j]
		}
	}
	return k
}

func containsAt(k string) bool {
	hasAt := false
	for i := 0; i < len(k); i++ {
		if k[i] == '~' {
			// M9-B： "~" 是 spill cell 指针加载的间接身份，可能转发到
			// 共享 heap 对象（同一对象经不同访问路径会停在 cell 或穿透到
			// heap，posID 不同）。间接身份不算完全具体化，护栏据此保守
			// 不抑制，避免把共享对象按访问路径拆成不相交实例（k8s_77796/
			// 89164 真竞态在 Test 入口种子后被误抑制的根因）。
			return false
		}
		if k[i] == '@' {
			hasAt = true
		}
	}
	return hasAt
}

// rootBindingSites（M7 R6-e）计算根对象 rt 能到达函数 f 的运行站点集合：
//   - f 作为 spawn 入口的站点（go f(rt) 把 rt 传入新协程）；
//   - 把 rt（或其别名）作为实参绑定到 f 形参的调用方 cb.caller 的运行站点
//     （同步调用传播调用方站点；经中间函数转手时 funcSites 已传递包含）。
//
// 这是 rt 在 f 内"可能存活"的站点上界。判定配对时把访问站点限制到该集合，
// 即可剔除"库函数被多个测试站点调用、但某个具体对象只由其中一个测试传入"
// 造成的跨激活假共享（ginkgo 构造器根 FP）。健全性：集合覆盖了 rt 到达 f 的
// 全部途径（同步绑定 + spawn），限制不会丢掉 rt 真正被访问的站点；全局对象
// 不经形参绑定、其访问站点不被该护栏限制（rootBindingSites 仅对 Alloc 根生效）。
func (sr *siteResolver) rootBindingSites(rt *Root, f *ssa.Function) map[int]bool {
	set := map[int]bool{}
	if f == nil {
		return set
	}
	for _, s := range sr.sites {
		if s.Entry == f {
			set[s.ID] = true
		}
	}
	// rt 在 f 内创建（f 是创建者）或经自由变量捕获 → rt 在 f 自身站点存活。
	if al, ok := rt.Base.(*ssa.Alloc); ok && al.Parent() == f {
		for _, s := range sr.funcSites[f] {
			set[s] = true
		}
	}
	for _, fv := range f.FreeVars {
		if sr.argMatchesRoot(fv, rt) {
			for _, s := range sr.funcSites[f] {
				set[s] = true
			}
			break
		}
	}
	for _, p := range f.Params {
		for _, cb := range sr.paramCtx[p] {
			if sr.argMatchesRoot(cb.arg, rt) {
				for _, s := range sr.funcSites[cb.caller] {
					set[s] = true
				}
			}
		}
	}
	return set
}

// argMatchesRoot 判断实参 v 解析出的根是否包含 rt（按根 ID 匹配）。
func (sr *siteResolver) argMatchesRoot(v ssa.Value, rt *Root) bool {
	if v == nil || rt == nil {
		return false
	}
	for _, l := range sr.res.resolve(v) {
		if l.Root != nil && l.Root.ID == rt.ID {
			return true
		}
	}
	return false
}

// bindingSiteDisjoint 把两条访问的站点限制到 rt 各自到达 a.Fn/b.Fn 的存活
// 站点集合后，若不再存在并行站点对，则抑制（跨激活假共享）。仅对 Alloc 根
// 生效；任一侧限制后为空说明该根在该函数的那些站点上根本不存活。
func bindingSiteDisjoint(rt *Root, a, b *Access, sr *siteResolver) bool {
	if rt == nil || rt.Base == nil {
		return false
	}
	if _, ok := rt.Base.(*ssa.Alloc); !ok {
		return false
	}
	as := sr.rootBindingSites(rt, a.Fn)
	bs := sr.rootBindingSites(rt, b.Fn)
	var ra, rb []int
	for _, s := range a.Sites {
		if as[s] {
			ra = append(ra, s)
		}
	}
	for _, s := range b.Sites {
		if bs[s] {
			rb = append(rb, s)
		}
	}
	_, _, parallel := distinctSites(ra, rb)
	return !parallel
}