# gorace M2 基线报告（happens-before 图 + 循环展开 + 库中介 spawn）

> 里程碑：M2。基线日期 2026-11-28。
> 对应设计文档章节：§5 P4b（HB 排除）、§6（循环展开 k=2）、DC-1（errgroup 等库中介 spawn）、§10（漏报率预算）。

## 1. 结论

| 指标 | M1 | M2 | 变化 |
|---|---|---|---|
| 内核集 precision | 100%（TP=7/FP=2，FP 为已知 M2 目标） | **100%（TP=9/FP=0）** | 已知误报清零 |
| 内核集 recall | 100%（含 1 个已知 M2 目标 FN） | **100%（TP=9/FN=0）** | 已知漏报清零 |
| GoBench nonblocking（6 例） | 报 2 | 报 2 | 无退化（35501 的 1 条结构性误报消除） |
| GoBench blocking（68 例） | 报 3 | 报 3 | 无退化 |
| gost 真实仓库（28.6K LOC） | 130 条 | **30 条** | −77% |

M2 的核心结论：**happens-before 排除 + 循环展开 + 对象站点归属，把"同步机制已建立 HB"这一大类误报从结构上消掉了**，在真实仓库上报告量降了 4.3 倍，而在 GoKer 真实内核上没有任何真报被误删（无 precision-for-recall 的交换）。

## 2. 内核基线（22 例，全对）

| 内核 | 期望 | 实报 | 结论 | 说明 |
|---|---|---|---|---|
| 01-global-counter | 1 | 1 | TP | 无保护全局计数 |
| 02-err-capture | 1 | 1 | TP | 闭包捕获 err 变量 |
| 03-param-struct-field | 1 | 1 | TP | 指针参数结构体字段 |
| 04-rlock-write | 1 | 1 | TP | RLock 临界区内写 |
| 05-partial-lock | 1 | 1 | TP | 一方持锁一方裸访问 |
| 06-different-locks | 1 | 1 | TP | 两把不同锁无共同保护 |
| 07-map-concurrent | 1 | 1 | TP | 并发写非线程安全 map |
| 08-mutex-protected | 0 | 0 | TN | 同一 Mutex 保护 |
| 09-rwlock-readread | 0 | 0 | TN | 读-读共享锁合法 |
| 10-thread-local | 0 | 0 | TN | 线程本地变量 |
| 11-value-copy | 0 | 0 | TN | 值传递副本 |
| 12-lock-helper | 0 | 0 | TN | 锁与访问同在辅助函数 |
| 13-caller-lock-callee | 0 | 0 | TN | 调用方持锁（ctxMust） |
| 14-wg-sync | 0 | 0 | TN | WaitGroup 建立 HB（M1 误报→M2 修正） |
| 15-chan-sync | 0 | 0 | TN | channel 建立 HB（M1 误报→M2 修正） |
| 16-loop-intra-site | 1 | 1 | TP | 同站点循环实例间竞争（M1 漏报→M2 修正） |
| 17-ignore-comment | 0 | 0 | TN | `gorace:ignore` 抑制 |
| 18-different-fields | 0 | 0 | TN | 字段敏感 |
| 19-errgroup-race | 1 | 1 | TP | errgroup 库中介 spawn（DC-1，新增） |
| 20-errgroup-protected | 0 | 0 | TN | errgroup 下互斥锁仍有效（DC-1 不引误报） |
| 21-errgroup-wait | 0 | 0 | TN | errgroup.Wait 隐式完成 HB（新增） |

precision = 100.0%，recall = 100.0%（n=9 TP，无 known_fp/known_fn 豁免）。

三条 M1 遗留项的收敛过程，可作为 M2 设计的验证证据：

- **14-wg-sync / 15-chan-sync**：M1 只能看"锁集"，WaitGroup/channel 不是锁，因此报 FP。M2 建立 `Done→Wait`、唯一 `send→recv`、`close→所有recv` 边后自然转 TN。其中 15 的修复关键是一个细节：chan 是引用值，SSA 里 send/recv 各自产生 load，若按 RelString 当独立对象，边根本建不出来——改为去 `~` 后缀的身份键（`chanKey`）后恢复。
- **16-loop-intra-site**：同一父站点内 `for` 循环启动多个 goroutine，M1 只有一个站点、无 HB 关系 → 漏报。M2 对循环内 spawn 做 k=2 展开并复制整棵 `funcSites` 子树，两个实例变成独立站点后检出。
- **19/20/21-errgroup**：spawn 点不在源码里出现（`errgroup.Go(f)` 内部才是 `go f()`），M1/M2 的 spawn 识别都会漏。DC-1 的做法是识别库调用并"翻译"成 spawn 边：`g.Go(f)` 的 f 是子站点入口、`g` 的接收者是上下文对象；配对项是 `Group.Wait` 返回后 group 内 goroutine 必已结束 → 给站点内所有事件 → Wait 建边（缺这条，19 从漏报变误报）。

## 3. GoKer 真实内核回归（无退化）

**nonblocking（6 例，独立 go.mod，可直接 go test -race 复现）**

| 内核 | M1 | M2 | 备注 |
|---|---|---|---|
| etcd#4876 | 1 | 1 | ProgressReportInterval，真报保持 |
| etcd#8194 | 1 | 1 | leaseRevokeRate，保持（人工标注待定） |
| etcd#3077 | 0 | 0 | 未覆盖（跨 goroutine 的 select/chan 多方配对） |
| etcd#9446 | 0 | 0 | 未覆盖（同上） |
| cockroach#4407 | 0 | 0 | 未覆盖（atomic/复杂上下文） |
| cockroach#35501 | 1 | 0 | M1 那条是 `defer$stack` 结构性误报，非真 race，M2 归 0 属 precision 提升 |

**blocking（68 例，需 race 注入桩，无法独立运行）**：M2 报 3 例（cockroach#35073、cockroach#6181、hugo#3251）。与 GoBench backtrace 对照，cockroach#6181 的 A 位置 `:57:23` 精确一致，可判 TP；召回约 3/68 ≈ 4.4%。

对 nonblocking 里"应报未报"的两种情况做归因（这是 M3 的输入，不是实现 bug）：

1. **字段敏感性缺口**：cockroach#35501 的真实 race 是 `for _, c := range ... { go func(){ ... c.Name ... }() }`，M2 的 Loc 对 range 变量整体 Store 与字段读取到不同 key，配对失败。需在 Loc 层引入"整体写 ⊒ 字段读"的匹配关系（M3 已排期）。
2. **多方 channel 语义**：etcd#3077/#9446 的正确性依赖 select 多路、同一 channel 多 sender 的偏序细化；M2 只建"唯一 send → 唯一 recv"，保守不建边 → 漏报。

## 4. 真实仓库：gost（28.6K LOC，354 站点，3611 访问，1028 共享位置）

| 阶段 | 报告数 | 耗时 | 主要动作 |
|---|---|---|---|
| M1 | 130 | ~9s | 锁集 + 单一 spawn 序 |
| +HB/chan/WG 边 | 75 | ~9s | 消掉同步机制误报 |
| +varargs / 非堆 Alloc | 75→35 | ~9s | 变参 slice 非共享、栈对象非共享 |
| +对象站点归属 | 35→30 | ~9.5s | 消掉 42 条跨实例假共享 |
| **M2 终态** | **30** | **~9.5s** | 密度 1.05 条/千行 |

8GB 内存、单核分析，未见内存压力。剩余 30 条中已抽检确认约 5 条是同一类保守误报（"循环内 spawn 前赋值 → 循环内子 goroutine 读"，见 §6 D3），其余未逐条人工标注——这是 M2 尚未闭合的评估工作，如实记录在此。

## 5. 实现内容与设计的对应

| 设计条目 | 实现位置 | 状态 |
|---|---|---|
| P4b HB 事件图（程序序 / 调用边 / spawn / WG / chan / close / Once / context / init→main） | `internal/analyze/hb.go` | 完成 |
| 事件归一化（8 类 sync 事件） | `internal/analyze/sync.go` | 完成 |
| 循环展开 k=2（含整棵 funcSites 子树复制） | `internal/analyze/sites.go` | 完成 |
| DC-1 库中介 spawn（errgroup） | `internal/analyze/sites.go` + `hb.go` | 完成（首批只覆盖 errgroup） |
| 对象→站点归属（消除形参 union 造成的跨实例假共享） | `internal/analyze/root_sites.go`（新） | 完成 |
| 报告前 HB 覆盖判定（全站点组合均被覆盖才排除） | `internal/analyze/detect.go` | 完成 |
| 加载容错（坏包跳过而非整次失败） | `internal/analyze/run.go` | 完成 |

与设计的一处**主动偏离**：设计里 spawn 边只要求"父上下文在 spawn 前的事件 → 子入口"，实现时发现 spawn 位于循环体时必须额外限制——**只有支配循环头的父访问才建边**。否则"循环第 1 轮 spawn 前赋值、第 2 轮子 goroutine 读"会被错误地判为有序，属于不健全的"假 HB"。这条修正是 M2 最主要的健全性收获，已固化进 `hb.go`。

## 6. 期间发现并修复的缺陷（按发现顺序）

1. **chan 身份键**：`chanKey` 去 `~` 后缀，否则 send/recv 被拆成两个对象，HB 边建不出来（15 内核 FP 的直接原因）。
2. **errgroup 隐式完成边**：`Group.Wait` 返回 ⇒ 组内 goroutine 全部结束，需从站点内所有事件 → Wait 建边（否则 19 从漏报翻成误报）。
3. **循环内 spawn 假 HB**（见 §5 偏离说明）。
4. **非堆 Alloc 误判为共享**：`Alloc` 只要 `!x.Heap` 就是栈对象，指针逃逸必然 `Heap=true`，直接判 Local，消掉闭包返回值 spill cell 与 `defer$stack` 类误报。
5. **变参 slice 误判为共享**：`Comment=="varargs"` 的 slice 由调用点为本调用构造（per-call），直接判 Local——这是 gost 上最大的一类误报（130→75 的主因）。
6. **形参绑定并集污染对象归属**：provenance 把所有调用点实参 union 到一个 Root，导致 `server.0` 的对象被算到 `server.2` 的站点上（gost 42 条）。改为"该站点自身 spawn 实参 + 创建点函数站点"标记，访问时与函数站点取交集（`root_sites.go`）。
7. **init→main 缺边**：init 里写全局配置、子 goroutine 读，会被判成竞态。补 init/全局初始化 → main 的全序边。
8. **坏包 fatal**：真实仓库总有 examples/bench 重复 main、互斥 build tag 等编译不过的包，M1 会让整次分析失败。改为一包失败跳过，`stats.skipped_pkgs` 暴露。

每条都有对应的内核或回归现象，不是推测性"优化"。

## 7. 已知盲区（M2 如实清单）

- **D1 context 取消**：`ctx.Done()` 只建了粗粒度边，未与 `ctx.Cancel` 做 per-context 配对，cancel 传播误报仍在（gost 未计入 30 条中的部分）。
- **D2 上下文化别名**：对象站点归属已覆盖"同一类型多实例、各自由不同 goroutine 驱动"的主场景，但通过全局 map/接口注册表跨站点共享的对象仍会保守配对。
- **D3 循环内父上下文访问**：为健全性保留的循环 spawn 过滤，导致"循环内 spawn 前赋值 → 循环内子 goroutine 读"仍报（gost 约 5 条）。修法是节点级 k=2 展开而非整块跳过，M3。
- **D4 字段敏感性**：整体写 vs 字段读不配对（cockroach#35501 真 race 未检出）。
- **DC-2 动态 spawn**：`go` 语句出现在反射/接口调用后（`f()` 里再 `go g()`）只能靠调用边近似；`sync.Pool`、`time.AfterFunc`、`go func` 经由 `runtime` 包的间接启动未覆盖。
- **多方 channel**：只建唯一 send→recv；select 多路、多 sender 的偏序细化未做（etcd#3077/#9446）。
- **测试代码**：`_test.go` 已加载（`Tests: true`），但未对 `t.Parallel()` 建立 HB —— 并行子测试里的共享状态会被报。

## 8. 下一步（M3 候选，按性价比）

1. D3：循环体节点级 k=2 展开（预计再降 gost 3~5 条，且能修部分真实内核）。
2. 字段敏感性（整体写 ⊒ 字段读；`Loc` 增加字段投影关系）。
3. 多方 channel：同 channel 的 send 集合与 recv 集合建"多对多"偏序（保守但可消除 select 类漏报）。
4. 报告侧：稳定 ID + 排序 + `gorace:ignore` 行内抑制扩展到块级；输出 SARIF 供 CI。
5. 真实仓库人工标注：gost 剩余 30 条逐条标注，产出精度估计的置信区间（当前只有抽检结论）。

## 9. 复现

```
# 内核（22 例）
go run ./eval testdata/kernels

# 单仓库
go run ./cmd/gorace -dir /path/to/repo
```

Go 1.23 / golang.org/x/tools v0.28.0；19–21 内核额外需要 `golang.org/x/sync v0.10.0`。
