package analyze

import (
	"sort"
	"go/types"

	"golang.org/x/tools/go/ssa"
)

// M5 R10c：单具体实现去虚化。
//
// 接口调用 i.M() 在 SSA 中是 IsInvoke，此前不建调用边、不绑接收者，
// 方法体被归到默认站点 0，接口路径上的共享访问整体漏报（h04、
// istio_16742 即此类）。这里做保守的去虚化：扫描程序运行时类型集合
// （prog.RuntimeTypes，覆盖所有 MakeInterface/断言出现过的类型），
// 若实现该接口的具体方法**恰好只有一个**且其声明在目标包内，则把
// 该 invoke 解析为该函数。多实现不解析（保持原有盲区，宁漏勿错）。
func buildInvokeTargets(prog *ssa.Program, funcs map[*ssa.Function]bool) map[*ssa.CallCommon]*ssa.Function {
	byObj := map[types.Object]*ssa.Function{}
	for _, fn := range sortedFuncs(funcs) {
		if o := fn.Object(); o != nil {
			byObj[o] = fn
		}
	}
	var runtime []types.Type
	runtime = append(runtime, prog.RuntimeTypes()...)
	sort.Slice(runtime, func(i, j int) bool {
		return types.TypeString(runtime[i], nil) < types.TypeString(runtime[j], nil)
	})

	out := map[*ssa.CallCommon]*ssa.Function{}
	cache := map[string]*ssa.Function{}
	for _, fn := range sortedFuncs(funcs) {
		for _, b := range fn.Blocks {
			for _, in := range b.Instrs {
				var c *ssa.CallCommon
				switch v := in.(type) {
				case *ssa.Call:
					c = &v.Call
				case *ssa.Go:
					c = &v.Call
				case *ssa.Defer:
					c = &v.Call
				}
				if c == nil || !c.IsInvoke() {
					continue
				}
				iface, ok := c.Value.Type().Underlying().(*types.Interface)
				if !ok {
					continue
				}
				key := types.TypeString(iface, nil) + "." + c.Method.Name()
				if f, done := cache[key]; done {
					if f != nil {
						out[c] = f
					}
					continue
				}
				target := uniqueImpl(runtime, iface, c.Method, byObj)
				cache[key] = target
				if target != nil {
					out[c] = target
				}
			}
		}
	}
	return out
}

// uniqueImpl 返回唯一实现 iface 中方法 m 的目标包函数；0 个或多个返回 nil。
func uniqueImpl(runtime []types.Type, iface *types.Interface, m *types.Func, byObj map[types.Object]*ssa.Function) *ssa.Function {
	seen := map[types.Object]bool{}
	var found *ssa.Function
	for _, T := range runtime {
		for _, U := range []types.Type{T, types.NewPointer(T)} {
			if !types.Implements(U, iface) {
				continue
			}
			sel := types.NewMethodSet(U).Lookup(m.Pkg(), m.Name())
			if sel == nil || !types.Identical(sel.Type(), m.Type()) {
				continue
			}
			o := sel.Obj()
			if seen[o] {
				continue
			}
			seen[o] = true
			if len(seen) > 1 {
				return nil // 多实现：不解析
			}
			found = byObj[o] // 声明不在目标包内则为 nil
		}
	}
	return found
}
