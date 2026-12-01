package analyze

import (
	"fmt"
	"go/constant"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/ssa"
)

// EvKind 归一化同步事件类型（M2：参与 happens-before 建模）。
type EvKind int

const (
	EvSend EvKind = iota
	EvRecv
	EvClose
	EvWGDone
	EvWGWait
	EvWGAdd
	EvOnceDo
	EvCtxCancel
	EvCtxDone
)

func (k EvKind) String() string {
	switch k {
	case EvSend:
		return "send"
	case EvRecv:
		return "recv"
	case EvClose:
		return "close"
	case EvWGDone:
		return "wgDone"
	case EvWGWait:
		return "wgWait"
	case EvWGAdd:
		return "wgAdd"
	case EvOnceDo:
		return "onceDo"
	case EvCtxCancel:
		return "ctxCancel"
	case EvCtxDone:
		return "ctxDone"
	}
	return "?"
}

// SyncEvent 一次同步操作。对象以 Loc.Key() 区分，同一对象的多个事件才能配对。
type SyncEvent struct {
	Kind     EvKind
	Instr    ssa.Instruction
	Fn       *ssa.Function
	Pos      token.Position
	Obj      string
	Target   ssa.Value // once.Do / errgroup.Go 的回调函数值
	Deferred bool      // 来自 defer：实际执行发生在函数退出时（M5 R1）
}

// syncOp 锁操作（供 P4a lockset 使用）。
type syncOp struct {
	isLock bool
	mode   LockMode
	locks  []string
}

type syncIndex struct {
	ops     map[ssa.Instruction]*syncOp
	events  []*SyncEvent
	wgOps   int
	chanOps int
	// deferUnlocks：函数内 defer 释放的锁键（M5 R1）。defer 的 Unlock 实际
	// 发生在函数退出时，不能在 defer 语句处从 must-lockset 中删除，因此在
	// lockset 的出口摘要阶段统一处理。
	deferUnlocks map[*ssa.Function][]string
}

// qualifiedName 返回 "pkgpath.Type.Method" 或 "pkgpath.Func"。
func qualifiedName(f *ssa.Function) string {
	if f == nil {
		return ""
	}
	if f.Signature != nil && f.Signature.Recv() != nil {
		t := f.Signature.Recv().Type()
		if p, ok := t.(*types.Pointer); ok {
			t = p.Elem()
		}
		if n, ok := t.(*types.Named); ok {
			o := n.Obj()
			if o.Pkg() != nil {
				return o.Pkg().Path() + "." + o.Name() + "." + f.Name()
			}
			return o.Name() + "." + f.Name()
		}
		return f.Name()
	}
	if f.Pkg != nil && f.Pkg.Pkg != nil {
		return f.Pkg.Pkg.Path() + "." + f.Name()
	}
	return f.Name()
}

func locKeys(ls []Loc) []string {
	out := make([]string, 0, len(ls))
	for _, l := range ls {
		out = append(out, l.Key())
	}
	return out
}

// chanKey 归一化 channel 对象键：chan 是引用值，"load 一次"不改变身份，
// 因此去掉指针解引用抽象后缀 "~"（否则 send 侧 `ch<-` 与 recv 侧 `<-ch`
// 会算成两个不同对象，HB 边建不出来）。
func chanKey(k string) string {
	for strings.HasSuffix(k, "~") {
		k = strings.TrimSuffix(k, "~")
	}
	return k
}

// selectCaseBlock 定位 select 第 i 个 case 的分支体块：SSA 将 select
//  lowering 为 Extract(#0)=命中序号，随后与常量比较的 If 链。返回
// "序号==i"一侧的后继块；定位失败返回 nil。
func selectCaseBlock(sel *ssa.Select, i int) *ssa.BasicBlock {
	refs := sel.Referrers()
	if refs == nil {
		return nil
	}
	var index *ssa.Extract
	for _, r := range *refs {
		if e, ok := r.(*ssa.Extract); ok && e.Index == 0 {
			index = e
			break
		}
	}
	if index == nil || index.Referrers() == nil {
		return nil
	}
	for _, r := range *index.Referrers() {
		bin, ok := r.(*ssa.BinOp)
		if !ok || (bin.Op != token.EQL && bin.Op != token.NEQ) {
			continue
		}
		other, isConst := constIntOf(bin.X, bin.Y, index)
		if !isConst || other != i {
			continue
		}
		for _, u := range *bin.Referrers() {
			iff, ok := u.(*ssa.If)
			if !ok || iff.Cond != bin {
				continue
			}
			eqSucc := iff.Block().Succs[0] // EQL 为真 → 相等分支
			if bin.Op == token.NEQ {
				eqSucc = iff.Block().Succs[1]
			}
			return eqSucc
		}
	}
	return nil
}

// constIntOf 返回二元比较中除 index 外的常量操作数值。
func constIntOf(x, y ssa.Value, index *ssa.Extract) (int, bool) {
	var c *ssa.Const
	switch {
	case x == index:
		c, _ = y.(*ssa.Const)
	case y == index:
		c, _ = x.(*ssa.Const)
	}
	if c == nil || c.Value == nil {
		return 0, false
	}
	v, ok := constant.Int64Val(constant.ToInt(c.Value))
	return int(v), ok
}

func buildSyncIndex(fset *token.FileSet, res *resolver, funcs map[*ssa.Function]bool) *syncIndex {
	idx := &syncIndex{ops: map[ssa.Instruction]*syncOp{}, deferUnlocks: map[*ssa.Function][]string{}}
	curDeferred := false
	add := func(k EvKind, in ssa.Instruction, fn *ssa.Function, objs []Loc, target ssa.Value) {
		if len(objs) == 0 {
			idx.events = append(idx.events, &SyncEvent{
				Kind: k, Instr: in, Fn: fn, Pos: fset.Position(in.Pos()),
				Obj: fmt.Sprintf("unknown|%p", in), Target: target, Deferred: curDeferred,
			})
			return
		}
		for _, o := range objs {
			key := o.Key()
			if k == EvSend || k == EvRecv || k == EvClose {
				key = chanKey(key)
			}
			idx.events = append(idx.events, &SyncEvent{
				Kind: k, Instr: in, Fn: fn, Pos: fset.Position(in.Pos()),
				Obj: key, Target: target, Deferred: curDeferred,
			})
		}
	}

	for _, fn := range sortedFuncs(funcs) {
		for _, b := range fn.Blocks {
			for _, in := range b.Instrs {
				curDeferred = false
				var c *ssa.CallCommon
				switch v := in.(type) {
				case *ssa.Send:
					idx.chanOps++
					add(EvSend, in, fn, res.chanLocs(v.Chan), nil)
					continue
				case *ssa.UnOp:
					if v.Op == token.ARROW {
						idx.chanOps++
						add(EvRecv, in, fn, res.chanLocs(v.X), nil)
					}
					continue
				case *ssa.Select:
					// M5 R10d：select 分支接收。事件节点 placement：
					// ① 全接收且无 default——任何路径都发生一次接收，事件
					//    放在 Select 指令处（汇聚块后的读被支配，可连边）。
					//    近似：多路接收按各通道分别建边（可能命中的是另一
					//    路），与唯一 send/recv 配对规则叠加后使用。
					// ② 混合 select——事件放在该接收分支的分支体首指令
					//    （分支体内的读被其支配）；定位失败则不建（保守）。
					idx.chanOps++
					allRecv := v.Blocking // Blocking=true 即无 default
					for _, st := range v.States {
						if st.Dir != types.RecvOnly {
							allRecv = false
							break
						}
					}
					for i, st := range v.States {
						if st.Dir != types.RecvOnly {
							continue
						}
						var evInstr ssa.Instruction = v
						if !allRecv {
							blk := selectCaseBlock(v, i)
							if blk == nil || len(blk.Instrs) == 0 {
								continue
							}
							evInstr = blk.Instrs[0]
						}
						add(EvRecv, evInstr, fn, res.chanLocs(st.Chan), nil)
					}
					continue
				case *ssa.Call:
					c = &v.Call
				case *ssa.Defer:
					// M5 R1：defer 的同步调用同样产生事件/锁效果，但执行
					// 时机在函数退出（Done→Wait 边、出口锁摘要按此语义建）。
					c = &v.Call
					curDeferred = true
				default:
					continue
				}
				if bi, ok := c.Value.(*ssa.Builtin); ok && bi.Name() == "close" && len(c.Args) > 0 {
					add(EvClose, in, fn, res.chanLocs(c.Args[0]), nil)
					continue
				}
				if c.IsInvoke() || len(c.Args) == 0 {
					continue
				}
				f := c.StaticCallee()
				if f == nil {
					continue
				}
				unlock := func() {
					keys := locKeys(res.resolve(c.Args[0]))
					if curDeferred {
						idx.deferUnlocks[fn] = append(idx.deferUnlocks[fn], keys...)
					} else {
						idx.ops[in] = &syncOp{isLock: false, locks: keys}
					}
				}
				lock := func(m LockMode) {
					if curDeferred {
						return // defer mu.Lock()：语句处并未持锁，不能计入 must
					}
					idx.ops[in] = &syncOp{isLock: true, mode: m, locks: locKeys(res.resolve(c.Args[0]))}
				}
				switch qualifiedName(f) {
				case "sync.Mutex.Lock":
					lock(Exclusive)
				case "sync.Mutex.Unlock":
					unlock()
				case "sync.RWMutex.Lock":
					lock(Exclusive)
				case "sync.RWMutex.RLock":
					lock(Shared)
				case "sync.RWMutex.Unlock", "sync.RWMutex.RUnlock":
					unlock()
				case "sync.WaitGroup.Add":
					idx.wgOps++
					add(EvWGAdd, in, fn, res.resolve(c.Args[0]), nil)
				case "sync.WaitGroup.Done":
					idx.wgOps++
					add(EvWGDone, in, fn, res.resolve(c.Args[0]), nil)
				case "sync.WaitGroup.Wait":
					idx.wgOps++
					add(EvWGWait, in, fn, res.resolve(c.Args[0]), nil)
				case "sync.Once.Do":
					if len(c.Args) > 1 && !curDeferred {
						add(EvOnceDo, in, fn, res.resolve(c.Args[0]), c.Args[1])
					}
				case "golang.org/x/sync/errgroup.Group.Wait":
					idx.wgOps++
					add(EvWGWait, in, fn, res.resolve(c.Args[0]), nil)
				}
			}
		}
	}
	return idx
}
