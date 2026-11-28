# gorace M1 基线报告

> 日期：2026-11-25 ｜ 阶段：M1（mutex-only 朴素判定基线）
> 对应设计：`../Go静态DataRace检测工具架构设计.md` §8 里程碑 M1

## 1. 结论

M1 出口标准达成：**端到端跑通 + 误报基线建立**。

- 自建内核集（18 个）：**有效 precision 100% / recall 100%**（扣除已标注的 M2 目标后）。
- 原始指标 precision 77.8% / recall 87.5%，其中全部偏差（2 FP + 1 FN）均为**预先标注、M2 消除**的已知项，无意外误报。
- 真实 GoBench GoKer 非阻塞内核端到端运行无崩溃，etcd#4876 命中真实竞态对象。

## 2. 自建内核基线（testdata/kernels）

| 内核 | 期望 | 报告数 | 判定 | 说明 |
|------|----|----|------|------|
| 01-global-counter | race | 1 | TP | 无保护全局计数 |
| 02-err-capture | race | 1 | TP | 惯用 err 闭包捕获 |
| 03-param-struct-field | race | 1 | TP | 指针参数结构体字段 |
| 04-rlock-write | race | 1 | TP | RLock 临界区内写 |
| 05-partial-lock | race | 1 | TP | 一方持锁一方裸访问 |
| 06-different-locks | race | 1 | TP | 两把不同锁 |
| 07-map-concurrent | race | 1 | TP | 并发写 map |
| 08-mutex-protected | 0 | 0 | TN | 同一 Mutex |
| 09-rwlock-readread | 0 | 0 | TN | 读-读共享锁 |
| 10-thread-local | 0 | 0 | TN | 线程本地 |
| 11-value-copy | 0 | 0 | TN | 值传递副本 |
| 12-lock-helper | 0 | 0 | TN | 锁在辅助函数内 |
| 13-caller-lock-callee-access | 0 | 0 | TN | ctxMust 跨函数 |
| 14-wg-sync | 0 | 1 | FP(已知,M2) | WaitGroup HB 未建模 |
| 15-chan-sync | 0 | 1 | FP(已知,M2) | channel HB 未建模 |
| 16-loop-intra-site | race | 0 | FN(已知,M2) | 同站点循环展开未做 |
| 17-ignore-comment | 0 | 0 | TN | gorace:ignore 抑制 |
| 18-different-fields | 0 | 0 | TN | 字段敏感 |

指标（GoBench 口径，每内核一个 bug）：

- 原始：TP=7 FP=2 FN=1 → precision 77.8%，recall 87.5%
- **M1 有效（扣除已知 M2 目标）：precision 100%，recall 100%**

## 3. 真实 GoKer 验证（gobench/goker/nonblocking）

| 内核 | 结果 | 备注 |
|------|------|------|
| etcd#4876 | TP（对象级） | 命中真实竞态全局 `ProgressReportInterval`，与 GoBench backtrace 一致 |
| etcd#8194 | 报 1 | 待标注 |
| cockroach#35501 | 报 1 | 待标注 |
| cockroach#4407 | FN | channel/接口中介，M2 目标 |
| etcd#3077 / #9446 | 0/解析异常 | 待查 |

定性结论：M1 能在真实内核上稳定运行并命中部分真实竞态；真实集 precision 需 M2（channel/HB）+ 人工标注后才能量化，对应设计 M3/M4 的真实仓库 FPR 目标。

## 4. M1 实现范围 vs 设计

已实现：P0 加载、P1 SSA（InstantiateGenerics）+ provenance 根解析、P2 goroutine 站点 + 锁操作归一化、P3 共享访问（参数/捕获/全局/字段规则）、P4a must-lockset + 函数摘要 + ctxMust、P5 朴素判定、每位置一对去重、gorace:ignore 抑制、text/JSON 报告。

M1 额外引入（sound 子集，提前于 M2）：**spawn HB-lite**——父上下文在 go 语句前、非循环的直线初始化访问 HB 子 goroutine 开始，消除"捕获变量 cell 初始化"这一大类结构性误报。

未实现（M2+）：channel/WaitGroup/Once/Context 的 HB 图与向量时钟、循环展开、库中介 spawn（DC-1）、Andersen/VTA 指针分析、SARIF/diff/增量。

## 5. M1 期间发现并修复的实现缺陷

1. 标准库/运行时 SSA 被纳入分析 → 数千误报；限定目标包后消除。
2. 值传递形参副本跨调用点假共享 → 按实参定义点分根 + Local 标记。
3. 闭包经创建边误传播到 main 站点 → 仅 go 使用的闭包不传播创建者站点。
4. 形参 spill cell 共享误判 → cell 槽位 Local，指针形参加载透明转发实参绑定链。
5. `inLoop` 回边方向 bug（前向边误判为回边）→ 修正为"s 支配 x"判据。

## 6. 已知盲区（与设计 §10 一致）

channel/WG 同步（→M2 HB）、同站点循环实例竞争（→M2 展开）、库中介并发 errgroup/ants（→M2 DC-1）、接口动态分发/reflect/cgo/unsafe（声明 out-of-scope）。

## 7. 下一步（M2）

HB 图 + 静态向量时钟（channel 配对、WG、Once、Context）→ 消除 14/15 类 FP；循环展开 k=2 → 消除 16 类 FN；DC-1 库中介 spawn 识别。每次调优同时输出 ΔFP/ΔFN。