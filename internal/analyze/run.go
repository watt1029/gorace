package analyze

import (
	"fmt"
	"go/types"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
)

// M9-B loopvar 策略（用户批准）：语言版本按 go.mod 声明判定；
// 无模块上下文的独立目录默认旧共享 loopvar 语义（保守不漏）。
//
// 背景：go1.22+ 每迭代新实例语义由类型检查语言版本驱动。有 go.mod 时
// go/packages 自动尊重声明版本；无 go.mod 时 module 模式直接加载失败，
// 而 GOPATH 模式默认工具链新语义——pre-1.22 代码的共享 loopvar 真竞态
// 会被语义性漏掉（探针：moby_27037 GOPATH 模式 0 报）。
// 对策：向上查找 go.mod；找不到则用 overlay 注入 go1.21 的虚拟 go.mod
// （不写目标目录磁盘），使加载成功且强制旧语义。
func ensureModuleContext(pcfg *packages.Config, dir string) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return
	}
	for d := abs; ; {
		if _, err := os.Stat(filepath.Join(d, "go.mod")); err == nil {
			return // 有模块上下文：尊重 go.mod 声明版本
		}
		parent := filepath.Dir(d)
		if parent == d {
			break
		}
		d = parent
	}
	pcfg.Overlay = map[string][]byte{
		filepath.Join(abs, "go.mod"): []byte("module gorace_adhoc\n\ngo 1.21\n"),
	}
}

// Run 执行 M2 流水线，dir 为目标 Go 模块/包目录。
func Run(dir string, cfg Config) (*Result, error) {
	pcfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax |
			packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports |
			packages.NeedDeps | packages.NeedModule,
		Dir:   dir,
		Tests: true,
	}
	ensureModuleContext(pcfg, dir)
	pkgs, err := packages.Load(pcfg, "./...")
	if err != nil {
		return nil, fmt.Errorf("load: %w", err)
	}
	var errs []string
	badPkg := map[*types.Package]bool{}
	packages.Visit(pkgs, nil, func(p *packages.Package) {
		if len(p.Errors) == 0 {
			return
		}
		badPkg[p.Types] = true
		for _, e := range p.Errors {
			errs = append(errs, e.Error())
		}
	})
	if len(pkgs) == 0 {
		return nil, fmt.Errorf("no packages found in %s", dir)
	}
	// 真实仓库常有示例/工具目录编译不过（重复 main、互斥 build tag 等），
	// 单个坏包不应让整次分析失败：跳过它们，只分析可加载的包。
	if len(badPkg) == len(pkgs) {
		return nil, fmt.Errorf("all %d packages failed to load: %v", len(pkgs), errs[:min(3, len(errs))])
	}

	// Tests:true 会为同一导入路径同时返回普通变体与测试变体（pkg [pkg.test]），
	// 二者 PkgPath 相同但 *types.Package 不同。若都送入 SSA，每个函数会生成两份
	// 站点/访问，跨变体配出大量假竞态（真实仓库上这是最大的一类结构性误报）。
	// 按 PkgPath 去重：优先无编译错误、优先测试变体（含 _test.go，覆盖更全）。
	byPath := map[string]*packages.Package{}
	for _, p := range pkgs {
		if p.Types == nil {
			continue
		}
		if cur, ok := byPath[p.PkgPath]; !ok || betterVariant(p, cur, badPkg) {
			byPath[p.PkgPath] = p
		}
	}
	initial := make([]*packages.Package, 0, len(byPath))
	for _, p := range byPath {
		initial = append(initial, p)
	}

	prog, _ := ssautil.AllPackages(initial, ssa.InstantiateGenerics|ssa.NaiveForm)
	prog.Build()
	// 只分析目标包：标准库/依赖的 SSA 仅用于类型解析，其内部并发不产生报告
	target := map[*types.Package]bool{}
	for _, p := range initial {
		if p.Types != nil && !badPkg[p.Types] {
			target[p.Types] = true
		}
	}
	funcs := map[*ssa.Function]bool{}
	for fn := range ssautil.AllFunctions(prog) {
		if fn.Pkg != nil && target[fn.Pkg.Pkg] {
			funcs[fn] = true
		}
	}

	// M8-A：多实现去虚化分两层——
	// 完整 may 目标集（invokeMulti）只作调用图完备性基础设施，供 M8-B
	// 二进制隔离/站点标签身份解析；精度流水线（站点传播/对象身份/锁集/
	// HB/新鲜度）仍用单目标解析。多目标 union 进精度流水线会撑爆根解析
	// 与 HB 节点（gost 实测 OOM / 44380 节点超 30000 闸门致调用边丢失），
	// 且设计文档规定多实现接口属 tainted 盲区，宁漏勿错。
	invokeMulti := buildInvokeTargets(prog, funcs)
	invokeSingle := map[*ssa.CallCommon][]*ssa.Function{}
	for c, fs := range invokeMulti {
		if len(fs) == 1 {
			invokeSingle[c] = fs
		}
	}
	res := newResolver(prog.Fset, funcs, invokeSingle)
	sites, funcSites := buildSites(prog.Fset, res, funcs)
	markRootSites(res, funcSites, sites)
	idx := buildSyncIndex(prog.Fset, res, funcs)
	accesses := extractAccesses(prog.Fset, funcs, funcSites, res)
	lr := computeLocksets(funcs, idx, sites, res)

	// 填充访问点有效锁集 = 函数内 must ∪ ctxMust
	for _, a := range accesses {
		m := lr.mustAt[a.Instr]
		eff := LockSet{}
		for k, v := range m {
			eff[k] = v
		}
		for k, v := range lr.ctxMust[a.Fn] {
			eff[k] = v
		}
		a.Must = eff
	}

	hb := buildHB(accesses, idx.events, funcSites, sites, res.invokeCallee)
	issues := detect(accesses, sites, funcSites, res, cfg, hb)

	stats := map[string]int{
		"functions":       len(funcs),
		"goroutine_sites": len(sites) - 1,
		"accesses":        len(accesses),
		"shared_locs":     countLocs(accesses),
		"wg_ops_seen":     idx.wgOps,
		"chan_ops_seen":   idx.chanOps,
		"sync_events":     len(idx.events),
		"hb_nodes":        hb.size(),
		"skipped_pkgs":    len(badPkg),
		"issues":          len(issues),
	}
	return &Result{Issues: issues, Stats: stats}, nil
}

func countLocs(as []*Access) int {
	seen := map[string]bool{}
	for _, a := range as {
		seen[a.Loc.Key()] = true
	}
	return len(seen)
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// betterVariant 在同一 PkgPath 的多个加载变体中择优：
// 无编译错误 > 测试变体（含 _test.go）> 编译文件更多。
func betterVariant(p, cur *packages.Package, badPkg map[*types.Package]bool) bool {
	pGood, curGood := !badPkg[p.Types], !badPkg[cur.Types]
	if pGood != curGood {
		return pGood
	}
	pTest := strings.Contains(p.ID, ".test]")
	curTest := strings.Contains(cur.ID, ".test]")
	if pTest != curTest {
		return pTest
	}
	return len(p.CompiledGoFiles) > len(cur.CompiledGoFiles)
}
