# M9：零漏报（soundness）转向——漏报审计 + 单内核双预设 + 对象身份对齐

## 概要

本 PR 把 gorace 的目标从"压误报"转向"**零漏报优先，FP 如实记录、不设门禁**"（用户决策）。落地漏报审计、loopvar 语言版本策略、单内核双预设输出架构（附录 C，用户批准）、函数值流分析、对象身份对齐，并修复收尾期发现的报告非确定性。**race-class 漏报率 73.1% → 38.5%（检出 7/26 → 16/26）**，内核/heldout 受控集全绿。

## 改动

### M9-A：漏报审计（docs）
- 重跑 GoKer 103 例，按 gobench ground truth 分类（blocking 68 死锁类范围外不计；race-class 26 = Data race 20 + Anonymous 4 + WaitGroup 2）。
- 测得 strict FN 70%（6/20）、race-class FN 73.1%（7/26）；逐条读漏报内核源码 + 探针归出 10 类根因（C1 Test 入口未种子、C2 函数值间接调用、C3 方法值接收者、C4 接口动态类型、C5 同站点多激活、C6 loopvar、C7 容器/返回值流根不一致、C8 builtin delete、C9 WaitGroup 内部状态、C10 整体读 vs 字段原子写）。
- 关键发现：**FP 抑制机制正是 FN 来源**。GRace 论文核实（Godel 12 小程序 FN 0%、Uber 14 例 21.4%→0% 靠循环展开×2、真实项目 FN 明确不测）。详见 eval/fn-audit-m9.md。

### M9-B：quick win + soundness 修复
- **B1 loopvar**：有 go.mod 尊重声明版本；无模块用 `packages.Config.Overlay` 注入 go1.21 虚拟 go.mod 强制旧共享 loopvar 语义（不写目标磁盘）。
- **B2** Test/Benchmark/Fuzz 入口各获独立站点；**B3** builtin delete/clear 建模 map 写 + Range 建模读；**B4** inLoop 改自然环计算。
- 挖出真 soundness bug：Test 种子后 k8s_77796/89164 真竞态被 siteDisjoint 误抑制（读侧穿透 heap、写侧停 spill cell，posID 不同误判不相交）→ containsAt 拒绝含 "~" 间接身份键（护栏保守不抑制）。

### M9-C1：单内核双预设（附录 C，用户批准）
- `Config.Preset`(precise|audit) + IsAudit（保留 --audit 兼容）；Issue 加 low 档 + SuppressedBy。
- 四条启发式抑制（freshPerInstance/activationLocalSkip/siteDisjoint/bindingSiteDisjoint）audit 降级 low+原因保留、precise 丢弃；sound 过滤两预设均丢弃。
- 不变量 **precise ⊆ audit**；dedupeIssues 置信度排序 high>medium>low。

### M9-C2：函数值流分析
- resolver.funcTargets 追踪函数常量/MakeClosure/MakeInterface·ChangeType·Convert 解包/Parameter/FreeVar/Phi/单存 spill cell 穿透/storedCallee，环截断+深度 8；接入 sites.go 非 invoke 且 StaticCallee=nil 分支。

### M9-C3a：合成包装器调用边补建
- buildSites 改工作 list，addEdge 发现的 Pkg==nil 合成目标纳入边构建（stdlib 体不分析防站点爆炸）。

### M9-D：对象身份对齐（合并 M8-B，解锁 Until 链）
- 根因：gorace 用 `ssa.NaiveForm` 建 SSA **不做逃逸分析**，`return &T{}` 的 complit Alloc Heap=false → resolve 误判 Local → 构造器返回对象字段访问被过滤。
- 三件协同：① allocEscapesReturn（经 Return 逃逸覆盖 Local=false）；② Call 具体化（有限回传 + 返回 cell 单存转发到构造器 heap Alloc）；③ 指针字段 points-to（fieldTargets）。
- 两处关键修正：单存 cell(n==1) 无条件转发穿透中间链；sync/channel cell 除外（交 chanLocs 专管，避免扰动 channel HB）。
- **race-class 11→16/26（FN 57.7%→38.5%）**，+5 TP（49404/81091/82239/82550/serving_6472 全 Data race）。

### M9-D 收尾：报告非确定性修复
- 现象：M9-D 在 gost 报告数抖动（26/24/141/308…），访问集稳定。
- 实证二分定位：**siteDisjoint 是唯一非确定性源**；根因是 sites.go buildSites 把 funcSites 的 `map[int]bool` 转 `[]int` 时 `for s := range set` 迭代序随机 → a.Sites 序抖动 → distinctSites 选不同 sa/sb → 抑制结果抖动。
- 修复：sites.go 站点切片 sort.Ints（根因）；hb.go collectCallSites/byCallee/perSite 排序（防御）；detect.go byRoot 按根 ID 排序 + 清理残留调试。

## 回归（全绿，确定）

| 指标 | M8 | M9 | 说明 |
|---|---|---|---|
| race-class 检出 | 7/26 | **16/26** | FN 73.1%→38.5% |
| 内核 / heldout | 14/14、21/21 | 14/14、21/21 | P=R=100% |
| gost precise | 3 | 27（×6 确定）| FP 按政策如实记录、不门禁 |
| quic-go | 6 | 16（×3 确定）| 同上 |
| precise ⊆ audit | — | missing=0 | gost precise=27 ⊆ audit=531 |

## 剩余 10 例 race-class FN（路线）
cockroach/4407、grpc/3090、istio/8144、istio/8214、kubernetes/13058、79631、81148、88331、moby/22941、serving/3148。需更深层字段链对齐 + C4 接口动态类型 + C9 WaitGroup 内部状态。

## 风险与如实记录
- FP 上升（gost 3→27、quic 6→16）是零漏报转向的预期代价，按用户政策不设门禁；audit 预设保留全部 low 档供审计。
- M8 死路（多目标 union 进精度流水线 OOM / HB 超闸门）未重蹈；M9-C4 两路负结果已回退并记录（eval/baseline-m9.md §10）。
- 详见 eval/baseline-m9.md（§1–12）与 eval/fn-audit-m9.md。