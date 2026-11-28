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

	emit := func(fn *ssa.Function, instr ssa.Instruction, l Loc, kind AccessKind) {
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
			Loc: l, Kind: kind, Instr: instr, Fn: fn, Pos: pos, Sites: sites,
		})
	}

	for fn := range funcs {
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
							emit(fn, v, Loc{Root: l.Root, Field: l.Field + ".*"}, Read)
						}
					}
				}
			}
		}
	}
	return out
}
