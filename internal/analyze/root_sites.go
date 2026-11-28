package analyze

import "golang.org/x/tools/go/ssa"

// markRootSites（M2 精度修正）：
//
// provenance 根解析会把多个调用点的实参 union 到同一个 Root（例如 *Server 方法
// 的 receiver 会绑定到所有 `&Server{}` 实参）。但每个实参只属于某一个 goroutine
// 实例（"每个测试各自 new 一个 server，再 go server.Run()"）。不做区分，同一 Root
// 的访问就会被按该函数的全部站点配对，产生跨实例假共享。
//
// 这里给每个对象补一份"可到达站点"集合：创建点函数的站点 + 真正 spawn 它的站点。
// 访问时与函数站点取交集（交集为空则保守回退全站点）。
//
// 注意必须用「该站点自身的 spawn 实参」，不能遍历 paramBinds——后者是所有调用点的
// 并集，会把本实例的对象标到别的实例站点上，反而消不掉假共享。
func markRootSites(res *resolver, funcSites map[*ssa.Function][]int, sites []*Site) {
	for _, s := range sites {
		if s.ID == 0 {
			continue
		}
		var args []ssa.Value
		switch {
		case s.Go != nil:
			args = s.Go.Call.Args
		case s.Call != nil:
			if c, ok := s.Call.(*ssa.Call); ok {
				args = c.Call.Args
			}
		}
		seen := map[ssa.Value]bool{}
		for _, a := range args {
			markValueSites(res, a, s.ID, funcSites, seen)
		}
	}
}

func markValueSites(res *resolver, v ssa.Value, site int, funcSites map[*ssa.Function][]int, seen map[ssa.Value]bool) {
	if v == nil || seen[v] {
		return
	}
	seen[v] = true

	mark := func(rt *Root) {
		if rt == nil {
			return
		}
		if rt.Sites == nil {
			rt.Sites = map[int]bool{}
		}
		rt.Sites[site] = true
	}

	switch x := v.(type) {
	case *ssa.Alloc:
		rt := res.root(res.posID(x), x.Type(), x)
		if p := x.Parent(); p != nil {
			if rt.Sites == nil {
				rt.Sites = map[int]bool{}
			}
			for _, s := range funcSites[p] {
				rt.Sites[s] = true
			}
		}
		mark(rt)
	case *ssa.Global:
		// 全局对象对所有站点可见：不设归属集合
	case *ssa.Parameter:
		for _, a := range res.paramBinds[x] {
			markValueSites(res, a, site, funcSites, seen)
		}
	case *ssa.FreeVar:
		for _, b := range res.freeBinds[x] {
			markValueSites(res, b, site, funcSites, seen)
		}
	case *ssa.MakeClosure:
		for _, b := range x.Bindings {
			markValueSites(res, b, site, funcSites, seen)
		}
	case *ssa.UnOp:
		markValueSites(res, x.X, site, funcSites, seen)
	case *ssa.ChangeType:
		markValueSites(res, x.X, site, funcSites, seen)
	case *ssa.Convert:
		markValueSites(res, x.X, site, funcSites, seen)
	case *ssa.MakeInterface:
		markValueSites(res, x.X, site, funcSites, seen)
	case *ssa.FieldAddr:
		markValueSites(res, x.X, site, funcSites, seen)
	case *ssa.IndexAddr:
		markValueSites(res, x.X, site, funcSites, seen)
	case *ssa.Slice:
		markValueSites(res, x.X, site, funcSites, seen)
	case *ssa.Phi:
		for _, e := range x.Edges {
			markValueSites(res, e, site, funcSites, seen)
		}
	case *ssa.MakeChan, *ssa.MakeMap, *ssa.MakeSlice:
		// 不可取地址，跳过
	default:
		for _, l := range res.resolve(v) {
			mark(l.Root)
		}
	}
}
