package analyze

import (
	"sort"
	"go/types"

	"golang.org/x/tools/go/ssa"
)

// M5 R10c：单具体实现去虚化。M8-A 扩展为多实现保守去虚化。
//
// 接口调用 i.M() 在 SSA 中是 IsInvoke，此前不建调用边、不绑接收者，
// 方法体被归到默认站点 0，接口路径上的共享访问整体漏报（h04、
// istio_16742 即此类）。这里做保守的去虚化：扫描程序运行时类型集合
// （prog.RuntimeTypes，覆盖所有 MakeInterface/断言出现过的类型），
// 收集实现该接口的全部目标包具体方法。
//
// M8-A：多实现不再放弃（原 uniqueImpl 返回 nil 是 quic-go 调用图
// 不完备的主因之一——spawn 藏在多实现接口后，站点 BFS 仅 6/357 可达）。
// 多目标是 may 语义：调用边/绑定/锁摘要按全部目标传播；同一 go 语句
// 的多个候选入口生成"备选站点"（Site.AltOf 同组），单实例 spawn 的
// 备选组内不配对（一次只运行一个实现），见 detect.go。
func buildInvokeTargets(prog *ssa.Program, funcs map[*ssa.Function]bool) map[*ssa.CallCommon][]*ssa.Function {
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

	out := map[*ssa.CallCommon][]*ssa.Function{}
	cache := map[string][]*ssa.Function{}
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
				if fs, done := cache[key]; done {
					if len(fs) > 0 {
						out[c] = fs
					}
					continue
				}
				targets := allImpls(runtime, iface, c.Method, byObj)
				cache[key] = targets
				if len(targets) > 0 {
					out[c] = targets
				}
			}
		}
	}
	return out
}

// allImpls 返回实现 iface 中方法 m 的全部目标包函数（按声明对象去重，
// 名称序稳定）。0 个返回 nil。
func allImpls(runtime []types.Type, iface *types.Interface, m *types.Func, byObj map[types.Object]*ssa.Function) []*ssa.Function {
	seen := map[types.Object]bool{}
	var found []*ssa.Function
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
			if f := byObj[o]; f != nil { // 声明不在目标包内则跳过
				found = append(found, f)
			}
		}
	}
	return found
}
