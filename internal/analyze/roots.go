package analyze

import (
	"fmt"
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
	// invokeCallee：单实现去虚化结果（M5 R10c，run.go 注入）。
	invokeCallee map[*ssa.CallCommon]*ssa.Function
	// M5：经内存（结构体字段/全局）中转的闭包调用解析。
	allFuncs   map[*ssa.Function]bool
	storeIdx   map[string][]*ssa.Function // Loc.Key → 存入该位置的闭包函数
	fieldIdx   map[string][]*ssa.Function // 类型+字段序号 → 闭包（容器中转根不一致时回退）
	storeBuilt bool
}

func newResolver(fset *token.FileSet, funcs map[*ssa.Function]bool, invoke map[*ssa.CallCommon]*ssa.Function) *resolver {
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
	}
	for fn := range funcs {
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
		f := r.invokeCallee[c]
		if f == nil || len(f.Params) == 0 {
			return
		}
		r.paramBinds[f.Params[0]] = append(r.paramBinds[f.Params[0]], c.Value)
		for i, p := range f.Params[1:] {
			if i < len(c.Args) {
				r.paramBinds[p] = append(r.paramBinds[p], c.Args[i])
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
				return r.resolve(x.X) // &local 的解引用即 local 本身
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
		return r.resolve(x.X)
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
		for fn := range r.allFuncs {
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
