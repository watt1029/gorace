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
				targets, done := cache[key]
				if !done {
					targets = allImpls(runtime, iface, c.Method, byObj)
					cache[key] = targets
				}
				if len(targets) > 1 {
					// M8-B：接收者类型驱动 narrowing（逐调用点）。多实现接口
					// 调用，若接收者值的动态类型唯一（经 MakeInterface 操作数
					// 类型语法提取），解析到该具体类型的方法。修复
					// sendStreamAckHandler.OnAcked 经多实现接口分发、单实现
					// 去虚化失败致接收者未绑定、锁键为空、ctxMust 交集空的 FP。
					// 仅按本调用点接收者实际类型 narrowing，不做全局 may union。
					if t := uniqueRecvType(c.Value); t != nil {
						if f := implForType(t, iface, c.Method, byObj); f != nil {
							targets = []*ssa.Function{f}
						}
					}
				}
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

// uniqueRecvType 提取接口接收者值的唯一动态具体类型。经 MakeInterface
// 的操作数类型语法得到（不依赖指针分析）；Phi 汇合多类型时返回 nil
// （不 narrowing，保守）。返回的类型可能是指针或值类型。
func uniqueRecvType(v ssa.Value) types.Type {
	var found types.Type
	var walk func(ssa.Value) bool
	walk = func(x ssa.Value) bool {
		switch t := x.(type) {
		case *ssa.MakeInterface:
			ct := t.X.Type()
			if found == nil {
				found = ct
			} else if !types.Identical(found, ct) {
				return false
			}
			return true
		case *ssa.Phi:
			for _, e := range t.Edges {
				if !walk(e) {
					return false
				}
			}
			return true
		case *ssa.ChangeType:
			return walk(t.X)
		case *ssa.TypeAssert:
			ct := t.Type()
			if found == nil {
				found = ct
			} else if !types.Identical(found, ct) {
				return false
			}
			return true
		}
		return false
	}
	if walk(v) {
		return found
	}
	return nil
}

// implForType 返回具体类型 t 上接口方法 m 的目标包 SSA 函数（若 t 实现
// iface 且方法声明在目标包内）。t 与 *t 都尝试。
func implForType(t types.Type, iface *types.Interface, m *types.Func, byObj map[types.Object]*ssa.Function) *ssa.Function {
	for _, U := range []types.Type{t, types.NewPointer(t)} {
		if !types.Implements(U, iface) {
			continue
		}
		sel := types.NewMethodSet(U).Lookup(m.Pkg(), m.Name())
		if sel == nil || !types.Identical(sel.Type(), m.Type()) {
			continue
		}
		if f := byObj[sel.Obj()]; f != nil {
			return f
		}
	}
	return nil
}
