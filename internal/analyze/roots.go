package analyze

import (
	"fmt"
	"sort"
	"go/token"
	"go/types"
	"strconv"

	"golang.org/x/tools/go/ssa"
)

// resolver 做按需的 provenance 根解析（M1 的轻量 points-to 替代）：
// 沿 SSA 值定义链回溯到 Alloc/Global；参数经调用点实参绑定、自由变量经
// MakeClosure 绑定展开。指针解引用用"指针位点抽象"（may-alias，宁多勿漏）。
// M2 将替换为 Andersen/VTA 指针分析（设计文档 P1）。
type resolver struct {
	fset       *token.FileSet
	paramBinds map[*ssa.Parameter][]ssa.Value
	freeBinds  map[*ssa.FreeVar][]ssa.Value
	rootCache  map[ssa.Value]*Root
	roots      map[ssa.Value][]Loc
	visiting   map[ssa.Value]bool
	// invokeCallee：去虚化结果（M5 R10c 单实现；M8-A 多实现 may 集，run.go 注入）。
	invokeCallee map[*ssa.CallCommon][]*ssa.Function
	// M5：经内存（结构体字段/全局）中转的闭包调用解析。
	allFuncs   map[*ssa.Function]bool
	storeIdx   map[string][]*ssa.Function // Loc.Key → 存入该位置的闭包函数
	fieldIdx   map[string][]*ssa.Function // 类型+字段序号 → 闭包（容器中转根不一致时回退）
	storeBuilt bool
	// M9-D：指针字段 points-to。字段地址 Loc.Key → 存入该指针字段的值。
	fieldTargets map[string][]ssa.Value
	fieldBuilt   bool
	// M5 R11：容器元素流。chan/map 中传入的对象与取出的值共享根。
	flowBuilt bool
	chanSends map[string][]ssa.Value // chanKey → send 的值
	mapStores map[string][]ssa.Value // map Loc.Key → 存入的值
}

func newResolver(fset *token.FileSet, funcs map[*ssa.Function]bool, invoke map[*ssa.CallCommon][]*ssa.Function) *resolver {
	r := &resolver{
		fset:         fset,
		paramBinds:   map[*ssa.Parameter][]ssa.Value{},
		freeBinds:    map[*ssa.FreeVar][]ssa.Value{},
		rootCache:    map[ssa.Value]*Root{},
		roots:        map[ssa.Value][]Loc{},
		visiting:     map[ssa.Value]bool{},
		invokeCallee: invoke,
		allFuncs:     funcs,
		storeIdx:     map[string][]*ssa.Function{},
		fieldIdx:     map[string][]*ssa.Function{},
		fieldTargets: map[string][]ssa.Value{},
		chanSends:    map[string][]ssa.Value{},
		mapStores:    map[string][]ssa.Value{},
	}
	for _, fn := range sortedFuncs(funcs) {
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				switch v := instr.(type) {
				case *ssa.Call:
					r.bindCall(&v.Call)
				case *ssa.Go:
					r.bindCall(&v.Call)
				case *ssa.Defer:
					r.bindCall(&v.Call)
				case *ssa.MakeClosure:
					if fn, ok := v.Fn.(*ssa.Function); ok {
						for i, fv := range fn.FreeVars {
							if i < len(v.Bindings) {
								r.freeBinds[fv] = append(r.freeBinds[fv], v.Bindings[i])
							}
						}
					}
				}
			}
		}
	}
	return r
}

func (r *resolver) bindCall(c *ssa.CallCommon) {
	if c.IsInvoke() {
		// M5 R10c：去虚化成功的接口调用——接收者绑定到接口值本身
		// （resolve 经 MakeInterface 透明到达具体对象），其余实参顺移。
		// M8-A：多实现时绑定到全部候选（may union，与 paramBinds 语义一致）。
		for _, f := range r.invokeCallee[c] {
			if len(f.Params) == 0 {
				continue
			}
			r.paramBinds[f.Params[0]] = append(r.paramBinds[f.Params[0]], c.Value)
			for i, p := range f.Params[1:] {
				if i < len(c.Args) {
					r.paramBinds[p] = append(r.paramBinds[p], c.Args[i])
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
			r.paramBinds[p] = append(r.paramBinds[p], c.Args[i])
		}
	}
}

// funcTargets 解析函数值 v 的全部静态目标函数（M9-C2 函数值流）。
// 追踪：函数常量/MakeClosure 直接目标；MakeInterface/ChangeType/Convert
// 解包；函数类型形参/自由变量经 paramBinds/freeBinds 绑定链回溯实参；
// Phi 取并；单存 spill cell 穿透；经字段/全局存储的闭包（storedCallee）。
// 覆盖 Until(f) 参数链、doWorkPiece 参数闭包、phase.f 字段函数值、
// 方法值等间接调用——此前 StaticCallee=nil 且非 invoke → 无调用边 →
// 被调函数体访问整体不可见（最大漏报类 ~11/19）。
// 环截断（seen）+ 深度上限保证终止；多目标返回 may 集。
func (r *resolver) funcTargets(v ssa.Value) []*ssa.Function {
	seen := map[ssa.Value]bool{}
	added := map[*ssa.Function]bool{}
	var out []*ssa.Function
	var walk func(ssa.Value, int)
	walk = func(v ssa.Value, depth int) {
		if v == nil || depth > 8 || seen[v] {
			return
		}
		seen[v] = true
		add := func(f *ssa.Function) {
			if f != nil && !added[f] {
				added[f] = true
				out = append(out, f)
			}
		}
		switch t := v.(type) {
		case *ssa.Function:
			add(t)
		case *ssa.Alloc:
			if t.Referrers() != nil {
				var only ssa.Value
				n := 0
				for _, rr := range *t.Referrers() {
					if st, ok := rr.(*ssa.Store); ok && st.Addr == t {
						only = st.Val
						n++
					}
				}
				if n == 1 {
					walk(only, depth+1)
				}
			}
		case *ssa.MakeClosure:
			if f, ok := t.Fn.(*ssa.Function); ok {
				add(f)
			}
		case *ssa.MakeInterface:
			walk(t.X, depth+1)
		case *ssa.ChangeType:
			walk(t.X, depth+1)
		case *ssa.Convert:
			walk(t.X, depth+1)
		case *ssa.Parameter:
			for _, a := range r.paramBinds[t] {
				walk(a, depth+1)
			}
		case *ssa.FreeVar:
			for _, a := range r.freeBinds[t] {
				walk(a, depth+1)
			}
		case *ssa.Phi:
			for _, e := range t.Edges {
				walk(e, depth+1)
			}
		case *ssa.UnOp:
			if t.Op == token.MUL {
				switch t.X.(type) {
				case *ssa.FreeVar, *ssa.Parameter, *ssa.Phi:
					walk(t.X, depth+1)
				}
				if al, ok := t.X.(*ssa.Alloc); ok && al.Referrers() != nil {
					var only ssa.Value
					n := 0
					for _, rr := range *al.Referrers() {
						if st, ok := rr.(*ssa.Store); ok && st.Addr == al {
							only = st.Val
							n++
						}
					}
					if n == 1 {
						walk(only, depth+1)
					}
				}
				add(r.storedCallee(t))
			}
		}
	}
	walk(v, 0)
	return out
}

func (r *resolver) root(id string, typ types.Type, base ssa.Value) *Root {
	if rt, ok := r.rootCache[base]; ok && base != nil {
		return rt
	}
	rt := &Root{ID: id, Typ: typ, Base: base}
	if base != nil {
		r.rootCache[base] = rt
	}
	return rt
}

func (r *resolver) posID(v ssa.Value) string {
	return r.fset.Position(v.Pos()).String()
}


// sortedFuncs 以稳定顺序返回函数集合。所有索引构建（paramBinds/storeIdx/
// chanSends/mapStores 等）按此顺序 append，保证 resolve 的递归遍历顺序确定，
// 从而环截断+记忆化的结果确定（消除 map 迭代导致的报告集合抖动）。
func sortedFuncs(funcs map[*ssa.Function]bool) []*ssa.Function {
	out := make([]*ssa.Function, 0, len(funcs))
	for fn := range funcs {
		out = append(out, fn)
	}
	sort.Slice(out, func(i, j int) bool {
		ki, kj := out[i].RelString(nil), out[j].RelString(nil)
		if ki != kj {
			return ki < kj
		}
		return out[i].Pos() < out[j].Pos()
	})
	return out
}

// resolve 返回值 v 可能指向/代表的抽象内存位置集合。
func (r *resolver) resolve(v ssa.Value) []Loc {
	if v == nil {
		return nil
	}
	if ls, ok := r.roots[v]; ok {
		return ls
	}
	if r.visiting[v] {
		return nil // 环：截断
	}
	r.visiting[v] = true
	defer delete(r.visiting, v)
	ls := r.resolveInner(v)
	r.roots[v] = ls
	return ls
}

func (r *resolver) union(vs []ssa.Value) []Loc {
	var out []Loc
	seen := map[string]bool{}
	for _, v := range vs {
		for _, l := range r.resolve(v) {
			if !seen[l.Key()] {
				seen[l.Key()] = true
				out = append(out, l)
			}
		}
	}
	return out
}

func (r *resolver) resolveInner(v ssa.Value) []Loc {
	switch x := v.(type) {
	case *ssa.Alloc:
		rt := r.root(r.posID(x), x.Type(), x)
		// 非堆分配：生命周期限于当前栈帧，其他 goroutine 不可能触及
		// （指针一旦逃逸，Go 必然把它分配在堆上，即 Heap=true）。
		// 这条规则消掉了"闭包返回值 spill cell / 局部收入变量"的结构性误报。
		if !x.Heap {
			rt.Local = true
		}
		// 变参 slice 由调用点为本调用构造（per-call），同一被调函数被多个站点
		// 调用时各实例互不共享。真实仓库中这是最大的一类结构性误报。
		if x.Comment == "varargs" {
			rt.Local = true
		}
		// 形参 spill cell：槽位本身每次调用独立（Local）。
		// 指针形参的指向物共享性在 UnOp 加载处透明转发到实参绑定链。
		if p, ok := r.paramCell(x); ok {
			_ = p
			rt.Local = true
		}
		// M9-D：NaiveForm 不做逃逸分析，return &T{} 的 complit Alloc
		// Heap=false 会被误判 Local（Until 链簇漏报根因）。经 Return 逃逸
		// （直接或经一层加载）的分配视为共享对象，覆盖 Local 判定。
		if rt.Local && allocEscapesReturn(x) {
			rt.Local = false
		}
		return []Loc{{Root: rt}}
	case *ssa.Global:
		id := x.Name()
		if x.Pkg != nil {
			id = x.Pkg.Pkg.Path() + "." + x.Name()
		}
		return []Loc{{Root: r.root(id, x.Type(), x)}}
	case *ssa.Parameter:
		// 值传递（struct/array/标量）形参是每次调用的独立副本：
		// 按绑定实参的定义点分根，避免跨调用点假共享（Uber"值-引用混淆"模式的反面）
		if !pointerLike(x.Type()) {
			var out []Loc
			for _, b := range r.paramBinds[x] {
				id := "copy:" + x.Name() + "@" + r.posID(b)
				rt := r.root(id, x.Type(), nil)
				rt.Local = true
				out = append(out, Loc{Root: rt})
			}
			if len(out) == 0 {
				rt := r.root("copy:"+x.Name()+r.posID(x), x.Type(), nil)
				rt.Local = true
				out = append(out, Loc{Root: rt})
			}
			return out
		}
		if bs := r.paramBinds[x]; len(bs) > 0 {
			return r.union(bs)
		}
		return []Loc{{Root: r.root("param:"+x.Name()+r.posID(x), x.Type(), x)}}
	case *ssa.FreeVar:
		if bs := r.freeBinds[x]; len(bs) > 0 {
			return r.union(bs)
		}
		return []Loc{{Root: r.root("free:"+x.Name()+r.posID(x), x.Type(), x)}}
	case *ssa.Phi:
		return r.union(x.Edges)
	case *ssa.FieldAddr:
		var out []Loc
		for _, l := range r.resolve(x.X) {
			out = append(out, Loc{Root: l.Root, Field: l.Field + "." + strconv.Itoa(x.Field)})
		}
		return out
	case *ssa.IndexAddr:
		var out []Loc
		for _, l := range r.resolve(x.X) {
			out = append(out, Loc{Root: l.Root, Field: l.Field + ".*"})
		}
		return out
	case *ssa.UnOp:
		if x.Op == token.MUL { // 指针加载
			if a, ok := x.X.(*ssa.Alloc); ok {
				if p, ok := r.paramCell(a); ok && pointerLike(p.Type()) {
					return r.union(r.paramBinds[p]) // 透过指针形参 cell 加载 → 实参指向物
				}
				// M5 R11：spill cell 存的是指针值（t := <-ch; p := &x 等）
				// → 加载转发到存入值的根（此前落在 cell 自身，Local 被过滤
				// 或归因错误）。非指针内容（标量 cell）仍即 cell 本身。
				if refs := a.Referrers(); refs != nil {
					var vals []ssa.Value
					allFlow := true
					allFlowOrCall := true
					for _, rr := range *refs {
						if st, ok := rr.(*ssa.Store); ok && st.Addr == a {
							vals = append(vals, st.Val)
							if !isFlowValue(st.Val) {
								allFlow = false
							}
							if !isFlowValue(st.Val) && !isCallResult(st.Val) {
								allFlowOrCall = false
							}
						}
					}
					// M9-D：单存 cell 转发到存入值（cell 内容恰为该值，sound）。
					// 穿透中间加载/Alloc/Call 链到构造器 heap 对象；Local 目标仍被
					// emitA 过滤，heap 目标交新鲜度护栏。sync/channel cell 除外
					//（其身份由 chanLocs/同步索引专管，转发会扰动 channel HB）。
					singleOK := len(vals) == 1 && !isSyncOrChan(a.Type())
					if singleOK || (len(vals) > 0 && (allFlow || sentCell(a) || allFlowOrCall)) {
						return r.union(vals)
					}
				}
				return r.resolve(x.X) // &local 的解引用即 local 本身
			}
			// M9-D：指针字段加载穿透到存入该字段的对象根。
			if _, ok := x.X.(*ssa.FieldAddr); ok {
				r.buildFieldTargets()
				var vs []ssa.Value
				for _, l := range r.resolve(x.X) {
					vs = append(vs, r.fieldTargets[l.Key()]...)
				}
				if len(vs) > 0 {
					return r.union(vs)
				}
			}
			var out []Loc
			for _, l := range r.resolve(x.X) {
				// M5：经自由变量/绑定链间接拿到的形参 spill cell，加载同样
				// 转发到实参指向物（否则 defer inner.Done() 的对象键落在
				// cell 上，与 main 里 inner.Wait() 的键不同，Done→Wait 边缺失）。
				if a, ok := l.Root.Base.(*ssa.Alloc); ok && l.Field == "" {
					if p, ok := r.paramCell(a); ok && pointerLike(p.Type()) {
						out = append(out, r.union(r.paramBinds[p])...)
						continue
					}
				}
				out = append(out, Loc{Root: l.Root, Field: l.Field + "~"})
			}
			return out
		}
		if x.Op == token.ARROW {
			// M5 R11：channel 接收值 = 该通道所有 send 值的根并集
			// （此前落在通道根本身，被 isSyncOrChan 过滤 → 漏报）。
			r.buildFlow()
			var vs []ssa.Value
			for _, l := range r.chanLocs(x.X) {
				vs = append(vs, r.chanSends[chanKey(l.Key())]...)
			}
			if len(vs) > 0 {
				return r.union(vs)
			}
			return []Loc{{Root: r.root("synth:"+r.posID(x), x.Type(), x)}}
		}
		return r.resolve(x.X)
	case *ssa.Lookup:
		// M5 R11：map 取值 = 该 map 所有存入值的根并集。
		if _, ok := x.X.Type().Underlying().(*types.Map); ok {
			r.buildFlow()
			var vs []ssa.Value
			for _, l := range r.resolve(x.X) {
				vs = append(vs, r.mapStores[l.Key()]...)
			}
			if len(vs) > 0 {
				return r.union(vs)
			}
		}
		return []Loc{{Root: r.root("synth:"+r.posID(x), x.Type(), x)}}
	case *ssa.Extract:
		// select 接收值 / map range 值：同样回溯元素流。
		r.buildFlow()
		switch src := x.Tuple.(type) {
		case *ssa.Select:
			if x.Index > 0 {
				ri := 0
				for _, st := range src.States {
					if st.Dir != types.RecvOnly {
						continue
					}
					ri++
					if ri == x.Index {
						var vs []ssa.Value
						for _, l := range r.chanLocs(st.Chan) {
							vs = append(vs, r.chanSends[chanKey(l.Key())]...)
						}
						if len(vs) > 0 {
							return r.union(vs)
						}
					}
				}
			}
		case *ssa.Next:
			if !src.IsString && x.Index == 2 {
				var vs []ssa.Value
				for _, l := range r.resolve(src.Iter) {
					vs = append(vs, r.mapStores[l.Key()]...)
				}
				if len(vs) > 0 {
					return r.union(vs)
				}
			}
		}
		return []Loc{{Root: r.root("synth:"+r.posID(x), x.Type(), x)}}
	case *ssa.ChangeType:
		return r.resolve(x.X)
	case *ssa.Convert:
		return r.resolve(x.X)
	case *ssa.MakeInterface:
		return r.resolve(x.X)
	case *ssa.TypeAssert:
		return r.resolve(x.X)
	case *ssa.Slice:
		return r.resolve(x.X)
	case *ssa.Const:
		return nil
	case *ssa.Call:
		// M9-D：Call 具体化（镜像 site_resolve 有限回传）。跟随静态被调
		// return 值，把不透明 Call 结果具体化到构造器 heap Alloc。
		if !x.Call.IsInvoke() {
			if f := x.Call.StaticCallee(); f != nil {
				var rets []ssa.Value
				for _, b := range f.Blocks {
					for _, in := range b.Instrs {
						if rt, ok := in.(*ssa.Return); ok && len(rt.Results) > 0 {
							rets = append(rets, rt.Results[0])
						}
					}
				}
				var fwd []ssa.Value
				for _, ret := range rets {
					if a, ok := ret.(*ssa.Alloc); ok && a.Referrers() != nil {
						var sv ssa.Value
						n := 0
						for _, rr := range *a.Referrers() {
							if st, ok := rr.(*ssa.Store); ok && st.Addr == a {
								sv = st.Val
								n++
							}
						}
						if n == 1 {
							fwd = append(fwd, sv)
							continue
						}
					}
					fwd = append(fwd, ret)
				}
				if len(fwd) > 0 {
					if ls := r.union(fwd); len(ls) > 0 {
						return ls
					}
				}
			}
		}
		return []Loc{{Root: r.root("synth:"+r.posID(x), x.Type(), x)}}
	default:
		// 不透明值（Call 结果等）：以定义点为合成根，保守 may-alias。
		return []Loc{{Root: r.root("synth:"+r.posID(v), v.Type(), v)}}
	}
}

// paramCell 判断 Alloc 是否为某形参的 spill cell（NaiveForm 下按名字匹配）。
func (r *resolver) paramCell(a *ssa.Alloc) (*ssa.Parameter, bool) {
	fn := a.Parent()
	if fn == nil {
		return nil, false
	}
	for _, p := range fn.Params {
		if p.Name() == a.Comment {
			return p, true
		}
	}
	return nil, false
}

// pointerLike 判断类型是否具有引用语义（slice 保守视为共享：header 副本但元素共享）。
func pointerLike(t types.Type) bool {
	switch t.Underlying().(type) {
	case *types.Pointer, *types.Map, *types.Chan, *types.Slice, *types.Interface, *types.Signature:
		return true
	}
	if b, ok := t.Underlying().(*types.Basic); ok && b.Kind() == types.UnsafePointer {
		return true
	}
	return false
}

// derefElem 去掉一层指针。
func derefElem(t types.Type) types.Type {
	if p, ok := t.(*types.Pointer); ok {
		return p.Elem()
	}
	return t
}

// isSyncOrChan 判断类型是否为同步原语内部/chan/atomic —— 这些位置不作为竞态候选。
func isSyncOrChan(t types.Type) bool {
	t = derefElem(t)
	switch u := t.Underlying().(type) {
	case *types.Chan:
		return true
	case *types.Named:
		_ = u
	}
	if n, ok := t.(*types.Named); ok {
		obj := n.Obj()
		if obj.Pkg() != nil {
			p := obj.Pkg().Path()
			if p == "sync" || p == "sync/atomic" {
				return true
			}
		}
	}
	return false
}

// locType 沿字段路径求 Loc 的类型（近似：路径含通配/解引用时返回元素类型或 nil）。
func locType(l Loc) types.Type {
	t := derefElem(l.Root.Typ)
	if l.Field == "" {
		return t
	}
	// 逐段走字段索引；遇到 .* 或 ~ 无法精确跟踪，返回 nil（放行，保守）。
	cur := t
	i := 0
	f := l.Field
	for i < len(f) {
		if f[i] == '~' || (f[i] == '.' && i+1 < len(f) && f[i+1] == '*') {
			return nil
		}
		if f[i] != '.' {
			return nil
		}
		j := i + 1
		for j < len(f) && f[j] >= '0' && f[j] <= '9' {
			j++
		}
		idx, err := strconv.Atoi(f[i+1 : j])
		if err != nil {
			return nil
		}
		st, ok := cur.Underlying().(*types.Struct)
		if !ok || idx >= st.NumFields() {
			return nil
		}
		cur = st.Field(idx).Type()
		i = j
	}
	return cur
}

func (r *resolver) describe(l Loc) string {
	name := "?"
	if l.Root.Base != nil {
		if g, ok := l.Root.Base.(*ssa.Global); ok {
			name = g.Name()
		} else if a, ok := l.Root.Base.(*ssa.Alloc); ok {
			name = a.Comment
			if name == "" {
				name = "local@" + r.posID(a)
			}
		} else {
			name = l.Root.ID
		}
	}
	if l.Field != "" {
		return fmt.Sprintf("%s%s", name, l.Field)
	}
	return name
}

// storedCallee 解析"从内存加载后调用"的函数值（entry.cancel() 类）：
// 加载源位置若全局恰好只存入过一个闭包/函数，则解析为该函数。
// 供 lockset 收集调用点 must（写侧闭包在调用方锁内执行）。
func (r *resolver) storedCallee(v ssa.Value) *ssa.Function {
	u, ok := v.(*ssa.UnOp)
	if !ok || u.Op != token.MUL {
		return nil
	}
	if !r.storeBuilt {
		r.storeBuilt = true
		for _, fn := range sortedFuncs(r.allFuncs) {
			for _, b := range fn.Blocks {
				for _, in := range b.Instrs {
					st, ok := in.(*ssa.Store)
					if !ok {
						continue
					}
					var cf *ssa.Function
					switch x := st.Val.(type) {
					case *ssa.MakeClosure:
						cf, _ = x.Fn.(*ssa.Function)
					case *ssa.Function:
						cf = x
					}
					if cf == nil {
						continue
					}
					for _, l := range r.resolve(st.Addr) {
						r.storeIdx[l.Key()] = append(r.storeIdx[l.Key()], cf)
					}
					if fa, ok := st.Addr.(*ssa.FieldAddr); ok {
						k := types.TypeString(fa.X.Type(), nil) + "#" + strconv.Itoa(fa.Field)
						r.fieldIdx[k] = append(r.fieldIdx[k], cf)
					}
				}
			}
		}
	}
	var found *ssa.Function
	n := 0
	for _, l := range r.resolve(u.X) {
		for _, f := range r.storeIdx[l.Key()] {
			if f != found {
				found = f
				n++
			}
		}
	}
	if n == 1 {
		return found
	}
	// 回退：加载源经容器（map 查找等）变成不透明根时，按"同类型同字段
	// 全局唯一存入闭包"解析（实例不敏感，lockset 的 meet 语义可承受）。
	if fa, ok := u.X.(*ssa.FieldAddr); ok {
		k := types.TypeString(fa.X.Type(), nil) + "#" + strconv.Itoa(fa.Field)
		var f2 *ssa.Function
		n2 := 0
		for _, f := range r.fieldIdx[k] {
			if f != f2 {
				f2 = f
				n2++
			}
		}
		if n2 == 1 {
			return f2
		}
	}
	return nil
}

// buildFieldTargets 惰性建立指针字段 points-to 索引（M9-D）。
func (r *resolver) buildFieldTargets() {
	if r.fieldBuilt {
		return
	}
	r.fieldBuilt = true
	for _, fn := range sortedFuncs(r.allFuncs) {
		for _, b := range fn.Blocks {
			for _, in := range b.Instrs {
				st, ok := in.(*ssa.Store)
				if !ok {
					continue
				}
				fa, ok := st.Addr.(*ssa.FieldAddr)
				if !ok || !pointerLike(fa.Type()) {
					continue
				}
				for _, l := range r.resolve(st.Addr) {
					r.fieldTargets[l.Key()] = append(r.fieldTargets[l.Key()], st.Val)
				}
			}
		}
	}
}

// buildFlow 惰性建立容器元素流索引（chan send / map store）。
func (r *resolver) buildFlow() {
	if r.flowBuilt {
		return
	}
	r.flowBuilt = true
	for _, fn := range sortedFuncs(r.allFuncs) {
		for _, b := range fn.Blocks {
			for _, in := range b.Instrs {
				switch st := in.(type) {
				case *ssa.Send:
					for _, l := range r.chanLocs(st.Chan) {
						k := chanKey(l.Key())
						r.chanSends[k] = append(r.chanSends[k], st.X)
					}
				case *ssa.MapUpdate:
					for _, l := range r.resolve(st.Map) {
						r.mapStores[l.Key()] = append(r.mapStores[l.Key()], st.Value)
					}
				}
			}
		}
	}
}

// chanLocs 归一化 channel 身份：spill cell（捕获/落地）两侧对称地
// 穿透到存入的 chan 值，避免"加载侧转发、捕获侧不转发"的键不一致。
func (r *resolver) chanLocs(v ssa.Value) []Loc {
	cur := r.resolve(v)
	// 多层 spill（闭包内 freevar 再落地）需迭代穿透到不动点。
	for i := 0; i < 4; i++ {
		var next []Loc
		changed := false
		for _, l := range cur {
			if a, ok := l.Root.Base.(*ssa.Alloc); ok && l.Field == "" {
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
					if len(vals) > 0 && allFlow {
						next = append(next, r.union(vals)...)
						changed = true
						continue
					}
				}
			}
			next = append(next, l)
		}
		cur = next
		if !changed {
			break
		}
	}
	return cur
}

// isFlowValue：值来自容器接收/取出（channel recv、map lookup/range、
// select 接收）。只有这类值的 spill cell 才做加载转发——普通指针
// 别名（p := &x）的转发会把大量每调用局部对象暴露成跨实例假共享。
func isFlowValue(v ssa.Value) bool {
	switch x := v.(type) {
	case *ssa.UnOp:
		return x.Op == token.ARROW
	case *ssa.Lookup:
		_, ok := x.X.Type().Underlying().(*types.Map)
		return ok
	case *ssa.Extract:
		switch x.Tuple.(type) {
		case *ssa.Select, *ssa.Next:
			return true
		}
	}
	return false
}

// allocEscapesReturn：NaiveForm 下 Alloc.Heap 不可靠。经 Return 逃逸
// （直接或经一层加载）的分配视为共享，覆盖误判 Local。M9-D。
func allocEscapesReturn(a *ssa.Alloc) bool {
	refs := a.Referrers()
	if refs == nil {
		return false
	}
	returned := func(v ssa.Value) bool {
		if v.Referrers() == nil {
			return false
		}
		for _, rr := range *v.Referrers() {
			if rt, ok := rr.(*ssa.Return); ok {
				for _, res := range rt.Results {
					if res == v {
						return true
					}
				}
			}
		}
		return false
	}
	if returned(a) {
		return true
	}
	for _, rr := range *refs {
		if u, ok := rr.(*ssa.UnOp); ok && u.Op == token.MUL && returned(u) {
			return true
		}
	}
	return false
}

// isCallResult：值是函数调用结果（含多返回 Extract）。M9-D。
func isCallResult(v ssa.Value) bool {
	switch x := v.(type) {
	case *ssa.Call:
		return true
	case *ssa.Extract:
		_, ok := x.Tuple.(*ssa.Call)
		return ok
	}
	return false
}

// sentCell：spill cell 的加载值被直接 send 到 channel——对象经通道
// 共享，加载应转发到存入的对象根（h29：生产者 &T{} 经 ch 传给消费者）。
func sentCell(a *ssa.Alloc) bool {
	refs := a.Referrers()
	if refs == nil {
		return false
	}
	for _, rr := range *refs {
		u, ok := rr.(*ssa.UnOp)
		if !ok || u.Op != token.MUL {
			continue
		}
		if u.Referrers() == nil {
			continue
		}
		for _, ur := range *u.Referrers() {
			if sd, ok := ur.(*ssa.Send); ok && sd.X == u {
				return true
			}
		}
	}
	return false
}
