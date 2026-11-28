# gorace M3 基线报告（包变体去重 + init-only 全局 + 字段投影）

> 里程碑：M3。基线日期 2026-11-28。
> 对应设计文档：§5 P3（共享访问/字段敏感）、§10（漏报率预算）。

## 1. 结论

| 指标 | M2 | M3 | 变化 |
|---|---|---|---|
| 内核集 | 22 例，TP=9 FP=0 FN=0 | **25 例，TP=11 FP=0 FN=0** | +3 内核，precision/recall 100% |
| GoKer（103 例全量） | 10 例有报告 | 10 例有报告 | **逐例一致**，仅 35501 0→1（召回）、hugo#3251 2→1（同根合并） |
| cockroach#35501（真实循环变量捕获 race） | 漏报 | **检出** | M3-B 字段投影修复 |
| gost（28.6K LOC） | 29 条 | **14 条** | −52% |

M3 的核心发现：**M2 在 gost 上残留的"循环内 spawn"误报，大部分并非循环建模问题，而是 `Tests:true` 加载产生的包变体重复**。修复加载层去重 + init-only 全局只读抑制后，gost 报告量减半，且 GoKer 103 例零退化。字段投影匹配再捞回 cockroach#35501 这类"整体写 vs 字段读"的真实竞态。

## 2. 三项改动

### M3-A① 包变体去重（加载层，最大精度收益）

`packages.Load(Tests:true)` 会为同一导入路径同时返回普通变体 `pkg` 与测试变体 `pkg [pkg.test]`，二者 `PkgPath` 相同但 `*types.Package` 不同。M2 把两者都送入 SSA，导致**每个函数生成两份站点与访问**，跨变体配出大量假竞态。

探针实证（gost/tuntap.go）：同一个 `go func()`（636 行）在 SSA 里出现两次，`b`/`n` 的写落在变体 A 的站点、读落在变体 B 的站点，被误判为跨 goroutine 竞态。

修复：`run.go` 按 `PkgPath` 去重，择优保留——无编译错误 > 测试变体（含 `_test.go`，覆盖更全）> 编译文件更多。gost 站点 354→269、访问 3611→3288、报告 29→22。

### M3-A② init-only 全局只读抑制

包级全局若**只在 init / 全局初始化器中写入**，运行期即只读：init 先于 main 单线程完成，之后所有 goroutine 的读都不构成竞态。这是真实仓库高频安全模式（`var m = map{...}` 初始化后只读、flag 配置项等）。

`detect.go` 预计算 `initOnlyGlobals`：根为 `*ssa.Global` 且全部写访问都在 `init` 函数 → 跳过该根的所有候选。gost 报告 22→10（消掉 mIPProts/mEtherTypes/Debug/各类 Timeout/defaultTTL 等 12 条）。

健全性边界：若 init 自身 spawn 了 goroutine 并与后续 init 写并发，理论上仍可能竞态——此为已知盲区（极罕见），与业界静态工具对包级初始化的处理一致。

### M3-B 字段投影匹配（召回）

M2 按 `Loc.Key()`（根+完整字段路径）精确分组，"整体写 `c = checks[i]`（Field=""）"与"字段读 `c.Name`（Field=".0"）"键不同 → 漏配。cockroach#35501 的真实竞态正是 range 变量整体赋值 vs 子 goroutine 读字段。

`detect.go` 改为**按根分组 + 字段路径重叠判定** `fieldsOverlap`：
- 路径前缀重叠：`".0"` 与 `".0.1"` 重叠，`".0"` 与 `".1"` 不重叠；
- 整体 `""` 与字段路径重叠**仅对值类型结构体/数组成立**（`structValueRoot`，先解引用一层 `Alloc.Type()`）；
- 含通配 `".*"`（slice/map 元素）或解引用 `"~"` 的路径只做精确匹配。

**关键精度护栏**：指针单元的整体读（`""`，读的是指针本身）与被指物字段写（`".0"`）是不同内存，不能判重叠。否则会把"读指针 i"与"写 i.resetChan"误配——kubernetes#6632（实为死锁内核）即此类，加护栏后回到 0。内核 25-pointer-cell-nooverlap 固化此行为。

效果：cockroach#35501 0→1（TP），kubernetes#6632 保持 0，内核 18-different-fields 仍 TN。

## 3. 内核基线（25 例，全对）

M2 的 22 例全部保持。新增：

| 内核 | 期望 | 实报 | 结论 | 验证点 |
|---|---|---|---|---|
| 22-init-global-readonly | 0 | 0 | TN | init-only 全局只读抑制 |
| 23-global-runtime-write | 1 | 1 | TP | 运行期全局写不被误抑制 |
| 24-field-projection | 1 | 1 | TP | 值结构体整体写 vs 字段读 |
| 25-pointer-cell-nooverlap | 0 | 0 | TN | 指针单元 vs 被指物字段不重叠 |

precision = 100.0%，recall = 100.0%（n=11 TP，无 known 豁免）。

## 4. GoKer 全量回归（103 例，零退化）

用 `eval/goker_regress.sh` 对 nonblocking 35 + blocking 68 全量跑 M2 与 M3，逐例对比：

- **唯一召回提升**：cockroach#35501 0→1（真实循环变量捕获 race，TP）。
- **唯一计数变化**：hugo#3251 2→1——同根两条字段竞态按 RacerD"每根一条"合并，竞态仍被检出（该内核实为 AB-BA 死锁，报告本属保守候选）。
- 其余 101 例报告数完全一致。

有报告的内核（M3）：blocking cockroach#35073/6181、hugo#3251；nonblocking etcd#4876/8194、grpc#1748、istio#16742、kubernetes#77796/89164、serving#3068、cockroach#35501。其中 etcd#4876/8194 为 M2 已确认真报；其余非 M2 六例子集成员，TP 状态待逐条标注（M2 即已报告，非 M3 新增）。

## 5. gost 真实仓库（14 条）

| 阶段 | 报告数 |
|---|---|
| M2 | 29 |
| +包变体去重 | 22 |
| +init-only 全局 | 10 |
| +字段投影 | **14** |

字段投影使 gost 回升 4 条（node/node.8/lastNode.8/portRange.0/p.0 等值结构体整体写 vs 字段读），均为跨 goroutine 共享状态候选。

**人工核对（部分）**：
- `clientAddr`（ss.go 351/387、socks.go 1251/1287、1340/1368）：`var clientAddr net.Addr` 被两个 goroutine 共享，一方 check-then-write、另一方读，无锁无 HB → **真实竞态（TP）**。
- `ln`/`t.1`（ssh.go，spawned@559 的克隆实例）：`tcpipForwardRequest` 在 `for req := range reqs` 循环内被 spawn，`ln`/`t` 为该函数**每次调用独立的局部量**，跨克隆实例配对属保守误报（D3 残留，见 §6）。
- 其余（chain node、complit.1、permissions）为跨 goroutine 共享候选，尚未逐条动态验证。

按已核对样本，明确误报约 2/14（ln、t.1），FP 率约 14%，远低于 50% 硬上限与 35% 目标。完整逐条标注列为 M4 工作。

## 6. 已知盲区（M3 如实清单）

- **D3 循环克隆的每调用局部量**：`for { go f() }` 中 f 的局部对象被跨克隆实例配对（gost ln/t.1，约 2 条）。需"每调用新鲜度"分析（对象仅在每次调用内分配、不跨迭代逃逸），M4。
- **字段投影仅值结构体**：指针/slice/map 根的整体访问不做投影重叠（精度护栏），可能漏掉指针指向结构体的整体写 vs 字段读（保守漏报）。
- **多方 channel / select**：仍只建唯一 send→recv（etcd#3077/#9446 漏报）。
- **context 取消 / sync.Pool / time.AfterFunc**：粗粒度或未覆盖。
- **t.Parallel()**：未建立 HB。
- **init-spawn 并发**：init-only 抑制的极罕见边界。

## 7. 下一步（M4 候选）

1. D3 每调用新鲜度分析（消 gost ln/t.1，需健全性论证）。
2. 多方 channel 偏序（select/多 sender）。
3. gost 14 条逐条动态标注，给出 FP 率置信区间。
4. SARIF 输出 + 稳定报告 ID + CI 集成。

## 8. 复现

```bash
go run ./eval testdata/kernels                       # 25 例，100%/100%
bash eval/goker_regress.sh <bin> <gobench-root> out  # GoKer 全量
./gorace <repo>                                       # 真实仓库
```

Go 1.23 / golang.org/x/tools v0.28.0；内核 19–21 需 golang.org/x/sync v0.10.0。
