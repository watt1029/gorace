package analyze

import (
	"go/token"

	"golang.org/x/tools/go/ssa"
)

// syncOp 归一化的同步操作（M1 仅锁操作参与判定；WG/channel 事件只计数，M2 建 HB）。
type syncOp struct {
	isLock bool
	mode   LockMode
	locks  []string // 锁对象 Loc.Key()
}

type syncIndex struct {
	ops     map[ssa.Instruction]*syncOp
	wgOps   int
	chanOps int
}

func buildSyncIndex(res *resolver, funcs map[*ssa.Function]bool) *syncIndex {
	idx := &syncIndex{ops: map[ssa.Instruction]*syncOp{}}
	for fn := range funcs {
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				switch v := instr.(type) {
				case *ssa.Send:
					idx.chanOps++
				case *ssa.UnOp:
					if v.Op == token.ARROW {
						idx.chanOps++
					}
				case *ssa.Call:
					c := &v.Call
					if c.IsInvoke() {
						continue
					}
					f := c.StaticCallee()
					if f == nil || len(c.Args) == 0 {
						continue
					}
					var op *syncOp
					switch f.RelString(nil) {
					case "(*sync.Mutex).Lock":
						op = &syncOp{isLock: true, mode: Exclusive}
					case "(*sync.Mutex).Unlock":
						op = &syncOp{isLock: false}
					case "(*sync.RWMutex).Lock":
						op = &syncOp{isLock: true, mode: Exclusive}
					case "(*sync.RWMutex).RLock":
						op = &syncOp{isLock: true, mode: Shared}
					case "(*sync.RWMutex).Unlock", "(*sync.RWMutex).RUnlock":
						op = &syncOp{isLock: false}
					case "(*sync.WaitGroup).Add", "(*sync.WaitGroup).Done", "(*sync.WaitGroup).Wait":
						idx.wgOps++
						continue
					default:
						continue
					}
					for _, l := range res.resolve(c.Args[0]) {
						op.locks = append(op.locks, l.Key())
					}
					idx.ops[v] = op
				}
			}
		}
	}
	return idx
}