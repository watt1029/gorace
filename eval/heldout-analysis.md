# heldout 留出集接入与结果分析（M5 前置）

> 日期：2026-12-01 · 被测版本 `6d01e4c`（M4）
> 来源：独立评估方 `gorace-eval`（另一会话产出），本次已把留出集并入本仓库：
> `testdata/heldout/`（35 例）+ `eval/gen_heldout.py`（生成脚本）
> 复核方式：本地重跑 + 逐条读源码定位到本仓库代码行 + 用 `go run -race` 校验标注

## 1. 复现结果（与独立评估一致）

```
go run ./eval testdata/heldout
TP=16 FP=7 FN=5   precision=69.6%  recall=76.2%  (n=28，含 7 例 TN 全对)
```

| 编号 | 用例 | 期望 | 实报 | 判定 | 直接原因 | 根因 |
|---|---|---|---|---|---|---|
| h22 | defer-unlock | 0 | 1 | FP | `defer wg.Done()` 不产生 Done 事件 | R1 |
| h30 | wait-then-read | 0 | 1 | FP | 同上 | R1 |
| h23 | rwmutex-defer | 0 | 1 | FP | `Lock` 与 `RLock` 被判无共同锁 | R2 |
| h26 | distinct-slice-index | 0 | 1 | FP | init 里 `make` 写全局 data，子协程读 | R3 |
| h33 | mutex-in-helper | 0 | 1 | FP | init 里写 `s = &S{...}`，子协程读 `s` | R3 |
| h32 | range-var-go123 | 0 | 2 | FP | Go 1.22+ 每迭代 range 变量被当单根 | R8 |
| h24 | select-recv | 0 | 1 | FP | `select` 分支接收未建模 | R10 |
| h04 | interface-method-write | 1 | 0 | FN | `i.Inc()` 是 Invoke，无调用边、无接收者绑定 | R10 |
| h12 | atomic-mixed | 1 | 0 | FN | 原子调用既不当访问也不当同步 | R10 |
| h19 | after-func | 1 | 0 | FN | `time.AfterFunc` 回调不建站点（sites=0） | R10 |
| h20 | tparallel | 1 | 0 | FN | `t.Run`/`t.Parallel` 不建站点（sites=0） | R10 |
| h29 | ptr-over-channel-race | 1 | 0 | FN | 消费者 `<-ch` 得到新根，不回溯生产者对象 | R11 |

h18（context 取消在途写）静态报 1，但 `go run -race` 0/5 未触发，属标注本身可疑，暂不计入。

## 2. 需要修正的自评口径（重要）

1. **内核 26/27 标注是错的**。`go run -race` 对两例各 3/3 次报出竞态，位置都是 `sink = t.n`——内核为落地局部量引入的全局 `sink` 被多个子协程无保护写，是真竞态。我们标注 `races: 0` 并把"报 0"记成 TN，等于把一个**漏报**记成了正确。
   - 影响：内核集真实是 TP 12 / FP 0 / **FN 2**（26、27），recall 12/14 ≈ 86%，不是 100%。
   - 修法：把 26/27 的 `sink` 改原子（等同 h34/h35），保留原本意图；另外新增一例专门测 R9 的已知 FN。
2. **GoKer 分母是 20 不是 103**。用 `gobench/configures/goker/*.json` 独立核对：103 例 subtype 分布为 Double locking 12、AB-BA 6、RWR 5、Channel 17、Channel & Lock 13、Channel & Context 8、Data race **20**、Anonymous function 4、Testing library 2 等。
   - 正确口径：数据竞争 20 例，命中 6（grpc_1748、etcd_8194、etcd_4876、istio_16742、kubernetes_77796、kubernetes_89164）→ **recall 30%**。
   - 若把 Anonymous function(4) 与 Testing library(2) 也算"竞争类"，分母 26，命中 7（多 cockroach_35501）→ 27%。
   - 另外 3 条报告落在死锁内核上（hugo_3251、cockroach_6181、cockroach_35073），经核对均为误报。
3. **gost 的仓库身份**要写清：是 `ginuerzh/gost` v2（含测试 28.6K LOC），不是 `go-gost/gost`。

## 3. 真实仓库复现（quic-go v0.40.1）

本地重跑：65 条报告 / 351 站点 / 7354 访问 / 22s。按 (A 位置, B 位置) 去重后 **16 个唯一配对**，其中 47 条是同一行 gomock 生成代码的重复：

```
47  internal/mocks/crypto_setup.go:601:13 <-> :601:4
2   integrationtests/self/self_suite_test.go:179 <-> :180
2   http3/server.go:340 <-> :688
2   conn_id_generator.go:103 <-> :110
1   其余 12 个配对
```

抽查 3 处源码，均为误报：
- `datagram_queue.go:48 <-> :124`：`h.closeErr = e; close(h.closed)` 与 `case <-h.closed: return h.closeErr`。close→recv 已有 HB，但发生在 select 分支里 → R10。
- `example/main.go:180 <-> :185`：`for _, b := range bs { bCap := b; go func(){ ... bCap ... }() }`，每迭代新建变量、写在 spawn 之前 → R4 + R8。
- `connection.go:1069 <-> :1075`：同一激活内相邻语句，根非 `*ssa.Alloc` → R6。

结论：真实仓库上"去重后 16 个配对里至少 13 个误报"这一判断成立，且**去重本身（R7）就能让 65 → 16**，是可交付性的当务之急。

## 4. 根因清单（定位到本仓库代码）

| # | 根因 | 代码位置 | 证据 |
|---|---|---|---|
| R1 | `buildSyncIndex` 只 switch `*ssa.Call`，无 `*ssa.Defer` 分支 | `internal/analyze/sync.go:143-192` | h22 `sync_events=2`（只有 Add/Wait，没有 Done）；`defer mu.Unlock()` 的锁释放也不进 `ops` |
| R2 | `protected()` 有写时要求 `ma==Exclusive && mb==Exclusive` | `internal/analyze/detect.go:231-243` | h23：读者持 RLock、写者持 Lock，同键却判"无共同锁" |
| R3 | init→main 边只连 `name=="main"` 的函数、且只连 site 0 的指令节点 | `internal/analyze/hb.go:318-337` | 测试包（无 main）完全无边 → hugo_3251、etcd_4876/8194、istio_16742；闭包/子协程不在 main 的指令集里 → h26、h33 |
| R4 | `cyclic` 规则把"循环体内、spawn 之前的访问"整体跳过 | `internal/analyze/hb.go:364-372` | quic-go example/main.go:180、hugo 类 |
| R5 | `instrBefore` 以"同块或支配"判先后，分支内的写不算先于汇聚块 | `internal/analyze/hb.go:108-123` | http3/client.go:122 |
| R6 | M4 激活内局部对象规则只对 `*ssa.Alloc` 根生效 | `internal/analyze/fresh.go`（`activationLocalSkip`） | quic-go 4 例根是类型断言/参数结果 |
| R7 | 报告按根对象取 best，缺失按源码配对去重 | `internal/analyze/detect.go:37-95` | gomock 一行 47 条重复 |
| R8 | Go 1.22+ 每迭代 range 变量/循环内 `:=` 新变量仍按单根建模 | `internal/analyze/access.go` + `roots.go` | h32 两处 |
| R9 | 站点实例化只展k=2 且只对"语法循环内的 go"；闭包内层 go 不继承外层循环的多实例性 | `internal/analyze/sites.go:165-180` | 内核 26/27 的 sink 写漏报；probes n5/n6 |
| R10 | select 接收、close→select-recv、接口 invoke、`time.AfterFunc`、`testing.t.Run/t.Parallel`、atomic 均未建模 | `sync.go`、`sites.go`、`roots.go` | h04/h12/h19/h20/h24 |
| R11 | 指针经 channel 传递后不回溯生产者根 | `roots.go` | h29 |

## 5. 建议的修复顺序（按投入产出）

**P0（都是小改动，直接消 heldout 4 条 FP + 真实仓库多数噪声）**
1. R1：`buildSyncIndex` 增加 `*ssa.Defer` 分支（Done / Unlock / RUnlock / Once.Do），并让函数摘要的 `removed` 包含 defer 释放。
2. R2：`protected` 改为"同键即保护，除双方都 Shared 且存在写"；`hasSharedOnly` 相应收紧。
3. R3：init 节点 → site 0 入口节点，并注册 `entryKey(0)` → site 0 全部节点（测试包、闭包随即都覆盖）。
4. R7：输出层按 `(LocDesc 归一化, A 位置, B 位置)` 去重，报告数与可读性立刻改善。

预计：heldout FP 7 → 3（h22/h30 由 R1 消、h23 由 R2 消、h26/h33 由 R3 消；h24、h32 仍在），quic-go 65 → 16。

**P1（中等改动，补召回与新噪声源）**
5. R9：站点"多实例"标记 + 允许同站点自配对（顺带修内核 26/27 的 sink 漏报）。
6. R4 + R8：用"每迭代新鲜度"替代 `cyclic` 整体跳过；range 变量按 go1.22 语义分迭代建模。
7. R10a：原子访问建模（原子-原子不竞态，原子-普通 竞态），修 h12。
8. R10b：库中介 spawn 扩展 `time.AfterFunc`、`testing.t.Run`（h19/h20）。
9. R10c：接口 invoke 单具体类型去虚化（h04）。
10. R5：`instrBefore` 改为"块可达性"而非支配（分支写）。

**P2（大改，先记账）**
11. R10d：select 接收 + close→select-recv 的 HB 细化（h24、datagram_queue）。
12. R11：channel 传递指针的根统一（h29）。
13. R6：激活规则从 Alloc 扩到 Param/类型断言根。
14. 单 goroutine 所有权（quic-go run-loop 类）——架构级，短期不承诺。

## 6. 本轮已做

- 引入 `testdata/heldout/`（35 例，独立 module，含 `expect.json`）与 `eval/gen_heldout.py`。
- `go run ./eval testdata/heldout` 可直接跑，结果与独立评估一致。
- 复核并确认需要修正的三项自评口径（§2），内核 26/27 的标注错误须在 M5 一并修。
