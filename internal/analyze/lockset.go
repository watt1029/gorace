package analyze

import "golang.org/x/tools/go/ssa"

// P4a：must-lockset 数据流（分支汇合取交集）+ 函数摘要（RELAY 相对 lockset 的 M1 简化）。
// 访问点有效锁集 = 函数内 must ∪ 所有调用点 must 的交集（ctxMust）。

type funcSummary struct {
	added   LockSet         // 函数返回时必然新持有的锁
	removed map[string]bool // 函数内释放的、非本函数获取的锁（来自调用方）
}

type lockResult struct {
	mustAt    map[ssa.Instruction]LockSet
	summaries map[*ssa.Function]*funcSummary
	ctxMust   map[*ssa.Function]LockSet
}

func lockEq(a, b LockSet) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

func lockMeet(a, b LockSet) LockSet {
	out := LockSet{}
	for k, v := range a {
		if bv, ok := b[k]; ok && bv == v {
			out[k] = v
		}
	}
	return out
}

func computeLocksets(funcs map[*ssa.Function]bool, idx *syncIndex, sites []*Site, res *resolver) *lockResult {
	lr := &lockResult{
		mustAt:    map[ssa.Instruction]LockSet{},
		summaries: map[*ssa.Function]*funcSummary{},
		ctxMust:   map[*ssa.Function]LockSet{},
	}

	// 调用点索引与 spawn 入口集合
	callSites := map[*ssa.Function][]ssa.Instruction{}
	spawnEntry := map[*ssa.Function]bool{}
	for _, s := range sites {
		if s.Entry != nil {
			spawnEntry[s.Entry] = true
		}
	}
	for _, fn := range sortedFuncs(funcs) {
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				var c *ssa.CallCommon
				switch v := instr.(type) {
				case *ssa.Call:
					c = &v.Call
				case *ssa.Defer:
					c = &v.Call
				}
				if c == nil {
					continue
				}
				if c.IsInvoke() {
					// M5 R10c 去虚化；M8-A 多实现：全部候选都记调用点
					for _, f := range res.invokeCallee[c] {
						callSites[f] = append(callSites[f], instr)
					}
					continue
				}
				f := c.StaticCallee()
				if f == nil {
					f = res.storedCallee(c.Value) // M5：经字段中转的闭包调用
				}
				if f != nil {
					callSites[f] = append(callSites[f], instr)
				}
			}
		}
	}

	// 全局不动点：反复扫描所有函数直到摘要稳定
	for pass := 0; pass < 10; pass++ {
		changed := false
		for _, fn := range sortedFuncs(funcs) {
			s, mustAt := analyzeFuncLocks(fn, idx, lr.summaries)
			for instr, m := range mustAt {
				lr.mustAt[instr] = m
			}
			old := lr.summaries[fn]
			if old == nil || !lockEq(old.added, s.added) || len(old.removed) != len(s.removed) {
				changed = true
			}
			lr.summaries[fn] = s
		}
		if !changed {
			break
		}
	}

	// ctxMust：所有静态调用点 must 的交集；入口函数（main/init/spawn）并入空集
	for _, fn := range sortedFuncs(funcs) {
		ctx := LockSet{}
		cs := callSites[fn]
		if fn.Name() == "main" || fn.Name() == "init" || spawnEntry[fn] || len(cs) == 0 {
			lr.ctxMust[fn] = ctx
			continue
		}
		first := true
		for _, ci := range cs {
			m := lr.mustAt[ci]
			if first {
				ctx = m.clone()
				first = false
			} else {
				ctx = lockMeet(ctx, m)
			}
		}
		lr.ctxMust[fn] = ctx
	}
	return lr
}

// analyzeFuncLocks 对单函数做前向 must 数据流，返回摘要与逐指令 must 状态。
func analyzeFuncLocks(fn *ssa.Function, idx *syncIndex, summaries map[*ssa.Function]*funcSummary) (*funcSummary, map[ssa.Instruction]LockSet) {
	empty := &funcSummary{added: LockSet{}, removed: map[string]bool{}}
	if fn == nil || len(fn.Blocks) == 0 {
		return empty, map[ssa.Instruction]LockSet{}
	}
	in := map[*ssa.BasicBlock]LockSet{}
	out := map[*ssa.BasicBlock]LockSet{}
	mustAt := map[ssa.Instruction]LockSet{}
	acquired := map[string]bool{} // 本函数内获取过的锁（defer 出口摘要用）

	transfer := func(b *ssa.BasicBlock, start LockSet, record bool) (LockSet, map[string]bool) {
		cur := start.clone()
		removed := map[string]bool{}
		for _, instr := range b.Instrs {
			if record {
				mustAt[instr] = cur.clone()
			}
			if op, ok := idx.ops[instr]; ok {
				for _, lk := range op.locks {
					if op.isLock {
						cur[lk] = op.mode
						acquired[lk] = true
					} else {
						if _, held := cur[lk]; !held {
							removed[lk] = true
						}
						delete(cur, lk)
					}
				}
				continue
			}
			if call, ok := instr.(*ssa.Call); ok && !call.Call.IsInvoke() {
				if f := call.Call.StaticCallee(); f != nil && f != fn {
					if s := summaries[f]; s != nil {
						for k := range s.removed {
							delete(cur, k)
						}
						for k, v := range s.added {
							cur[k] = v
						}
					}
				}
			}
		}
		return cur, removed
	}

	for i := 0; i < 1000; i++ {
		changed := false
		for _, b := range fn.Blocks {
			var st LockSet
			if b.Index == 0 {
				st = LockSet{}
			} else {
				first := true
				for _, p := range b.Preds {
					po := out[p]
					if po == nil {
						continue
					}
					if first {
						st = po.clone()
						first = false
					} else {
						st = lockMeet(st, po)
					}
				}
				if st == nil {
					st = LockSet{}
				}
			}
			if old, ok := in[b]; !ok || !lockEq(old, st) {
				changed = true
			}
			in[b] = st
			o, _ := transfer(b, st, false)
			out[b] = o
		}
		if !changed {
			break
		}
	}

	// 收敛后重放：记录逐指令 must、收集 removed、求返回块交集
	added := LockSet{}
	first := true
	removed := map[string]bool{}
	for _, b := range fn.Blocks {
		o, rm := transfer(b, in[b], true)
		for k := range rm {
			removed[k] = true
		}
		isExit := len(b.Succs) == 0
		if !isExit && len(b.Instrs) > 0 {
			_, isExit = b.Instrs[len(b.Instrs)-1].(*ssa.Return)
		}
		if isExit {
			// M5 R1：defer 的 Unlock 在函数退出时执行——出口持有集中去掉
			// 这些锁；若锁并非本函数获取（来自调用方），计入 removed 摘要。
			for _, lk := range idx.deferUnlocks[fn] {
				delete(o, lk)
				if !acquired[lk] {
					removed[lk] = true
				}
			}
			if first {
				added = o
				first = false
			} else {
				added = lockMeet(added, o)
			}
		}
	}
	return &funcSummary{added: added, removed: removed}, mustAt
}
