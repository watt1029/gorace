package analyze

import (
	"fmt"

	"golang.org/x/tools/go/ssa"
)

// P5 朴素判定（M1）：
// 同一 Loc 的访问对，至少一写、站点可并行（M1：不同站点即视为可能并行）、
// 无有效共同锁保护 → 报告。每个 Loc 至多一条（RacerD 策略）。
func detect(accesses []*Access, sites []*Site, res *resolver, cfg Config) []Issue {
	byLoc := map[string][]*Access{}
	for _, a := range accesses {
		byLoc[a.Loc.Key()] = append(byLoc[a.Loc.Key()], a)
	}

	var issues []Issue
	for _, group := range byLoc {
		var best *Issue
		for i := 0; i < len(group); i++ {
			for j := i + 1; j < len(group); j++ {
				a, b := group[i], group[j]
				if a.Kind == Read && b.Kind == Read {
					continue
				}
				sa, sb, parallel := distinctSites(a.Sites, b.Sites)
				if !parallel {
					continue // M1：同站点迭代间竞争不判（M2 循环展开）
				}
				// spawn HB-lite（Go 内存模型：go 语句前的父上下文操作 HB 子 goroutine 开始）：
				// 仅处理"初始化先于 spawn"的直线代码模式，循环内不适用。
				if orderedBeforeSpawn(a, sb, sites) || orderedBeforeSpawn(b, sa, sites) {
					continue
				}
				if protected(a.Must, b.Must, a.Kind == Write || b.Kind == Write) {
					continue
				}
				conf := "high"
				if len(a.Must) > 0 || len(b.Must) > 0 {
					conf = "medium" // 有锁但无共同保护：可能涉及 M2 的 HB 场景
				}
				reason := "两个 goroutine 站点访问同一内存位置，无共同锁保护"
				if hasSharedOnly(a.Must, b.Must) && (a.Kind == Write || b.Kind == Write) {
					reason = "写访问仅受 RLock（共享锁）保护，读锁不互斥写"
					conf = "high"
				}
				iss := Issue{
					LocKey:     a.Loc.Key(),
					LocDesc:    res.describe(a.Loc),
					Confidence: conf,
					Reason:     reason,
					A:          refOf(a, sa, sites),
					B:          refOf(b, sb, sites),
				}
				if best == nil || (best.Confidence != "high" && conf == "high") {
					best = &iss
				}
			}
		}
		if best != nil {
			issues = append(issues, *best)
		}
	}
	return issues
}

func distinctSites(as, bs []int) (int, int, bool) {
	for _, x := range as {
		for _, y := range bs {
			if x != y {
				return x, y, true
			}
		}
	}
	return 0, 0, false
}

func containsSite(ss []int, s int) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

// inLoop 判断块是否处于循环中：自身或任一支配者存在回边（边 x→s 为回边 iff s 支配 x）。
func inLoop(b *ssa.BasicBlock) bool {
	for x := b; x != nil; x = x.Idom() {
		for _, s := range x.Succs {
			for y := x; y != nil; y = y.Idom() {
				if y == s {
					return true
				}
			}
		}
	}
	return false
}

// orderedBeforeSpawn 证明访问 a 必然先于 childSite 的 spawn 发生（M1 的 sound HB 子集）。
func orderedBeforeSpawn(a *Access, childSite int, sites []*Site) bool {
	if childSite <= 0 || childSite >= len(sites) || containsSite(a.Sites, childSite) {
		return false // a 也可能运行在子站点内，不能按父上下文排序
	}
	goInstr := sites[childSite].Go
	if goInstr == nil || a.Fn != goInstr.Parent() {
		return false
	}
	ab, sb := a.Instr.Block(), goInstr.Block()
	ab.Parent().DomPreorder()
	if inLoop(ab) {
		return false // 循环内的"之前"不可靠
	}
	if ab == sb {
		ai, si := -1, -1
		for i, in := range ab.Instrs {
			if in == a.Instr {
				ai = i
			}
			if in == goInstr {
				si = i
			}
		}
		return ai >= 0 && si >= 0 && ai < si
	}
	for b := sb; b != nil; b = b.Idom() {
		if b == ab {
			return true // ab 支配 spawn 块且不在循环中
		}
	}
	return false
}

// protected 判断共同锁是否足以保护该访问对：
// 含写访问时仅 Exclusive 持有的共同锁有效；读-读对 Shared 也有效。
func protected(a, b LockSet, hasWrite bool) bool {
	for k, ma := range a {
		if mb, ok := b[k]; ok {
			if !hasWrite {
				return true
			}
			if ma == Exclusive && mb == Exclusive {
				return true
			}
		}
	}
	return false
}

func hasSharedOnly(a, b LockSet) bool {
	for k, ma := range a {
		if mb, ok := b[k]; ok && ma == Shared && mb == Shared {
			return true
		}
	}
	return false
}

func refOf(a *Access, site int, sites []*Site) AccessRef {
	spawn := "-"
	if site > 0 && site < len(sites) {
		spawn = fmt.Sprintf("%s:%d", sites[site].Pos.Filename, sites[site].Pos.Line)
	}
	return AccessRef{
		Pos:   fmt.Sprintf("%s:%d:%d", a.Pos.Filename, a.Pos.Line, a.Pos.Column),
		Kind:  a.Kind.String(),
		Site:  site,
		Spawn: spawn,
	}
}