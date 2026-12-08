// Package analyze 实现 gorace M1 分析流水线：
// P0 加载 -> P1 SSA/绑定索引 -> P2 并发建模 -> P3 共享访问 -> P4a must-lockset -> P5 朴素判定。
// M1 范围：仅 mutex/RWMutex 保护判定；无 happens-before（channel/WG 同步在 M2 引入）。
package analyze

import (
	"go/token"
	"go/types"

	"golang.org/x/tools/go/ssa"
)

// Root 抽象内存位置的根：一个分配点（Alloc/Global）或一个不透明合成根。
type Root struct {
	ID    string // 全局唯一：源码位置或全限定名
	Typ   types.Type
	Base  ssa.Value
	Local bool         // 每次调用独立的副本/参数 cell：永不跨 goroutine 共享
	Sites map[int]bool // 该对象实际可到达的站点（创建点 + 被 spawn 实参带入）；nil 表示不限
}

// Loc = 根 + 字段路径。字段路径 ".0.1" 表示字段链，".*" 表示 slice/map 元素折叠，
// "~" 后缀表示一次指针解引用抽象（M1 的指针位点抽象，may-alias）。
type Loc struct {
	Root  *Root
	Field string
}

func (l Loc) Key() string { return l.Root.ID + l.Field }

type AccessKind int

const (
	Read AccessKind = iota
	Write
)

func (k AccessKind) String() string {
	if k == Write {
		return "write"
	}
	return "read"
}

// Access 一次共享内存访问。
type Access struct {
	Loc    Loc
	Kind   AccessKind
	Instr  ssa.Instruction
	Fn     *ssa.Function
	Pos    token.Position
	Sites  []int   // 可能运行在哪些 goroutine 站点（0 = main）
	Must   LockSet // P4a 填充：访问点必然持有的锁（含 ctxMust）
	Atomic bool    // sync/atomic 访问（M5 R10a）：原子-原子不竞态，原子-普通混用竞态
}

// Site 抽象 goroutine：每个 go 语句（或等价的库中介 spawn）一个站点，
// 循环内多次启动会额外产生一个克隆站点（M2 循环展开 k=2）。
type Site struct {
	ID      int
	Go      *ssa.Go         // 原生 go 语句；库中介 spawn 时为 nil
	Call    ssa.Instruction // 库中介 spawn 的调用指令（如 errgroup.Go）
	Entry   *ssa.Function
	Pos     token.Position
	CloneOf int    // 克隆站点指向原始站点 ID，0 表示非克隆
	Group   string // 库中介 spawn 的协调对象 Loc.Key()（errgroup.Group），用于隐式完成边
}

type LockMode int

const (
	Exclusive LockMode = iota
	Shared
)

// LockSet 锁集合，key 为锁对象的 Loc.Key()。
type LockSet map[string]LockMode

func (s LockSet) clone() LockSet {
	out := make(LockSet, len(s))
	for k, v := range s {
		out[k] = v
	}
	return out
}

// Issue 一条竞态报告（每个内存位置至多一条）。
type Issue struct {
	LocKey       string    `json:"loc"`
	LocDesc      string    `json:"loc_desc"`
	Confidence   string    `json:"confidence"` // high | medium | low
	Reason       string    `json:"reason"`
	SuppressedBy string    `json:"suppressed_by,omitempty"` // low 档：命中的启发式抑制（audit 预设降级保留）
	A            AccessRef `json:"a"`
	B            AccessRef `json:"b"`
}

type AccessRef struct {
	Pos   string `json:"pos"`
	Kind  string `json:"kind"`
	Site  int    `json:"site"`
	Spawn string `json:"spawn"` // goroutine 创建位置（main 站点为 "-"）
}

type Config struct {
	Audit  bool   // 兼容旧开关：等价于 Preset="audit"
	Preset string // "precise"（默认，CI 低噪声）| "audit"（零漏报审计，启发式抑制降级为 low）
}

// IsAudit 报告是否启用 audit 预设（单内核双预设，附录 C）。
func (c Config) IsAudit() bool { return c.Preset == "audit" || c.Audit }

type Result struct {
	Issues []Issue        `json:"issues"`
	Stats  map[string]int `json:"stats"`
}
