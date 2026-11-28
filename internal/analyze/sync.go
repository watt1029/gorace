package analyze

import (
	"fmt"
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
	Kind   EvKind
	Instr  ssa.Instruction
	Fn     *ssa.Function
	Pos    token.Position
	Obj    string
	Target ssa.Value // once.Do / errgroup.Go 的回调函数值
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

func buildSyncIndex(fset *token.FileSet, res *resolver, funcs map[*ssa.Function]bool) *syncIndex {
	idx := &syncIndex{ops: map[ssa.Instruction]*syncOp{}}
	add := func(k EvKind, in ssa.Instruction, fn *ssa.Function, objs []Loc, target ssa.Value) {
		if len(objs) == 0 {
			idx.events = append(idx.events, &SyncEvent{
				Kind: k, Instr: in, Fn: fn, Pos: fset.Position(in.Pos()),
				Obj: fmt.Sprintf("unknown|%p", in), Target: target,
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
				Obj: key, Target: target,
			})
		}
	}

	for fn := range funcs {
		for _, b := range fn.Blocks {
			for _, in := range b.Instrs {
				switch v := in.(type) {
				case *ssa.Send:
					idx.chanOps++
					add(EvSend, in, fn, res.resolve(v.Chan), nil)
				case *ssa.UnOp:
					if v.Op == token.ARROW {
						idx.chanOps++
						add(EvRecv, in, fn, res.resolve(v.X), nil)
					}
				case *ssa.Call:
					c := &v.Call
					if bi, ok := c.Value.(*ssa.Builtin); ok && bi.Name() == "close" && len(c.Args) > 0 {
						add(EvClose, in, fn, res.resolve(c.Args[0]), nil)
						continue
					}
					if c.IsInvoke() || len(c.Args) == 0 {
						continue
					}
					f := c.StaticCallee()
					if f == nil {
						continue
					}
					switch qualifiedName(f) {
					case "sync.Mutex.Lock":
						idx.ops[in] = &syncOp{isLock: true, mode: Exclusive, locks: locKeys(res.resolve(c.Args[0]))}
					case "sync.Mutex.Unlock":
						idx.ops[in] = &syncOp{isLock: false, locks: locKeys(res.resolve(c.Args[0]))}
					case "sync.RWMutex.Lock":
						idx.ops[in] = &syncOp{isLock: true, mode: Exclusive, locks: locKeys(res.resolve(c.Args[0]))}
					case "sync.RWMutex.RLock":
						idx.ops[in] = &syncOp{isLock: true, mode: Shared, locks: locKeys(res.resolve(c.Args[0]))}
					case "sync.RWMutex.Unlock", "sync.RWMutex.RUnlock":
						idx.ops[in] = &syncOp{isLock: false, locks: locKeys(res.resolve(c.Args[0]))}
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
						if len(c.Args) > 1 {
							add(EvOnceDo, in, fn, res.resolve(c.Args[0]), c.Args[1])
						}
					case "golang.org/x/sync/errgroup.Group.Wait":
						idx.wgOps++
						add(EvWGWait, in, fn, res.resolve(c.Args[0]), nil)
					}
				}
			}
		}
	}
	return idx
}
