package analyze

import (
	"go/token"
	"go/types"
	"os"
	"strconv"
	"strings"

	"golang.org/x/tools/go/ssa"
)

// extractAccesses 提取共享内存访问（P3 的 M1 实现：参数/捕获/全局/字段规则
// 由 provenance 根解析隐式覆盖；channel/context 传递规则在 M2）。
func extractAccesses(fset *token.FileSet, funcs map[*ssa.Function]bool,
	funcSites map[*ssa.Function][]int, res *resolver) []*Access {

	var out []*Access
	seen := map[string]bool{}
	lines := map[string][]string{}

	suppressed := func(pos token.Position) bool {
		ls, ok := lines[pos.Filename]
		if !ok {
			data, err := os.ReadFile(pos.Filename)
			if err == nil {
				ls = strings.Split(string(data), "\n")
			}
			lines[pos.Filename] = ls
		}
		if pos.Line > 0 && pos.Line <= len(ls) {
			return strings.Contains(ls[pos.Line-1], "gorace:ignore")
		}
		return false
	}

	emitA := func(fn *ssa.Function, instr ssa.Instruction, l Loc, kind AccessKind, atomic bool) {
		if l.Root.Local || isSyncOrChan(l.Root.Typ) {
			return
		}
		if lt := locType(l); lt != nil && isSyncOrChan(lt) {
			return
		}
		key := l.Key() + "|" + strconv.Itoa(int(instr.Pos())) + "|" + kind.String()
		if seen[key] {
			return
		}
		seen[key] = true
		pos := fset.Position(instr.Pos())
		if suppressed(pos) {
			return
		}
		// 对象归属站点过滤：形参 union 会把"A 实例的对象"算到 B 实例的站点上，
		// 造成跨实例假共享。取函数站点与对象可到达站点的交集（为空则保守回退）。
		sites := funcSites[fn]
		if l.Root.Sites != nil {
			var inter []int
			for _, s := range sites {
				if l.Root.Sites[s] {
					inter = append(inter, s)
				}
			}
			if len(inter) > 0 {
				sites = inter
			}
		}
		out = append(out, &Access{
			Loc: l, Kind: kind, Instr: instr, Fn: fn, Pos: pos, Sites: sites, Atomic: atomic,
		})
	}
	emit := func(fn *ssa.Function, instr ssa.Instruction, l Loc, kind AccessKind) {
		emitA(fn, instr, l, kind, false)
	}

	for _, fn := range sortedFuncs(funcs) {
		if len(funcSites[fn]) == 0 {
			continue // 不可达函数
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				switch v := instr.(type) {
				case *ssa.Store:
					for _, l := range res.resolve(v.Addr) {
						emit(fn, v, l, Write)
					}
				case *ssa.UnOp:
					if v.Op == token.MUL {
						for _, l := range res.resolve(v.X) {
							emit(fn, v, l, Read)
						}
					}
				case *ssa.MapUpdate:
					for _, l := range res.resolve(v.Map) {
						emit(fn, v, Loc{Root: l.Root, Field: l.Field + ".*"}, Write)
					}
				case *ssa.Lookup:
					if _, ok := v.X.Type().Underlying().(*types.Map); ok {
						for _, l := range res.resolve(v.X) {
							emitA(fn, v, Loc{Root: l.Root, Field: l.Field + ".*"}, Read, false)
						}
					}
				case *ssa.Range:
					// M9-B3：range 遍历 map/slice 是对底层存储的读。
					// 此前未建模 → flush 类"range 读 vs 写"竞态整体漏报
					//（k8s_81148 / serving_3148 的读侧）。
					for _, l := range res.resolve(v.X) {
						emitA(fn, v, Loc{Root: l.Root, Field: l.Field + ".*"}, Read, false)
					}
				case *ssa.Call:
					// M9-B3：builtin delete/clear 是 map 写。SSA 中它们是
					// builtin Call 而非 MapUpdate，此前未发射写访问 →
					// etcd_9446 / k8s_79631 的写侧整体缺失。
					if bi, ok := v.Call.Value.(*ssa.Builtin); ok {
						if (bi.Name() == "delete" || bi.Name() == "clear") && len(v.Call.Args) > 0 {
							for _, l := range res.resolve(v.Call.Args[0]) {
								emit(fn, v, Loc{Root: l.Root, Field: l.Field + ".*"}, Write)
							}
						}
						continue
					}
					// M5 R10a：sync/atomic 访问。原子-原子同址不构成竞态；
					// 原子与普通访问混用即竞态（Go 内存模型）。函数形式
					// atomic.AddInt64(&n,…) 与方法形式 (*atomic.Int64).Add 同构。
					if v.Call.IsInvoke() || len(v.Call.Args) == 0 {
						continue
					}
					f := v.Call.StaticCallee()
					if f == nil {
						continue
					}
					qn := qualifiedName(f)
					if !strings.HasPrefix(qn, "sync/atomic.") {
						continue
					}
					name := qn[len("sync/atomic."):]
					if i := strings.LastIndex(name, "."); i >= 0 {
						name = name[i+1:] // Int64.Add → Add
					}
					var kind AccessKind
					switch {
					case strings.HasPrefix(name, "Load"):
						kind = Read
					case strings.HasPrefix(name, "Store"), strings.HasPrefix(name, "Add"),
						strings.HasPrefix(name, "Swap"), strings.HasPrefix(name, "CompareAndSwap"),
						strings.HasPrefix(name, "And"), strings.HasPrefix(name, "Or"):
						kind = Write
					default:
						continue
					}
					for _, l := range res.resolve(v.Call.Args[0]) {
						emitA(fn, v, l, kind, true)
					}
				}
			}
		}
	}
	return out
}
