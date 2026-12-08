# gorace 漏报审计（M9-A）

> 日期：2026-12-03 ｜ 背景：用户新目标——零漏报（soundness）优先，暂不压误报。
> 本报告量化当前漏报率，并对全部漏报内核做根因分类（含探针实验证据）。

## 1. 漏报率统计

Ground truth：gobench GoKer 标注（configures/goker/*.json）。103 例 = blocking 68（死锁类，**不在 data race 检测范围，不计漏报**）+ nonblocking 35。

nonblocking 35 例 subtype 分布：Data race 20、Anonymous function 4、WaitGroup 2、Misuse channel 6、Testing library 2、Order violation 1。

| 口径 | 总数 | 检出 | 漏报 | **漏报率** | 召回率 |
|---|---|---|---|---|---|
| strict（仅 Data race） | 20 | 6 | 14 | **70.0%** | 30.0% |
| race-class（Data race + Anonymous function + WaitGroup） | 26 | 7 | 19 | **73.1%** | 26.9% |
| 自建内核 testdata/kernels | 14 | 14 | 0 | 0% | 100% |
| 留出集 testdata/heldout | 21 | 21 | 0 | 0% | 100% |

- 自建内核/留出集 0 漏报**不能外推**：它们是按已实现能力设计的小用例，GoKer 才是真实代码分布。
- 真实项目（gost/quic-go）**无完整 ground truth，漏报率不可测**；已知 TP 之外是否存在漏报无法断言。
- Misuse channel / Order violation / Testing library 共 9 例多数不表现为 data race（如 send-on-closed-channel panic），属范围外；若未来扩到"并发缺陷"口径需另行定义。

## 2. 逐例漏报清单（race-class 19 例）

| 内核 | subtype | 根因类（多标签） |
|---|---|---|
| etcd_9446 | Data race | C8（builtin delete 未建模为写） |
| grpc_3090 | Data race | C4（接口经存储字段分发，接收者未绑定） |
| istio_16742 | Data race | C7（map range 值流根不一致）+ C4 |
| istio_8144 | Data race | C2（sync.Map.Range 库回调）+ C3（方法值 c.callback） |
| istio_8214 | Data race | C4（嵌入接口链）+ C10（整体结构读 vs 字段原子写） |
| kubernetes_49404 | Data race | C1（读侧在 Test 体 defer）+ C2（函数类型方法 h()）+ C7（slice 容器流） |
| kubernetes_79631 | Data race | C2（Until 参数链）+ C3（方法值）+ C8（delete） |
| kubernetes_81091 | Data race | C2（doWorkPiece 参数闭包）+ C4（slice range 接口元素） |
| kubernetes_81148 | Data race | C2（Until 参数链）+ C3（方法值） |
| kubernetes_82239 | Data race | C1（写侧 test.test 在 Test 体）+ C2/C3（go Until(ctrl.volumeWorker)） |
| kubernetes_82550 | Data race | C5（同 spawn 站点多激活不配对） |
| kubernetes_88331 | Data race | C2（Until 参数链）+ C3（方法值） |
| serving_3148 | Data race | C2（phase.f() 字段函数值）+ C3（方法值 c.reconcileKPA）+ C4 |
| serving_6472 | Data race | C1（IsReady 在 Test 体）+ C4（嵌入接口链）+ C7（queue 容器流）+ Cond 盲区 |
| kubernetes_70892 | Anonymous | C2（doWorkPiece 参数闭包） |
| moby_22941 | Anonymous | C1（range 写在 Test 体）+ C6（loopvar 语义） |
| moby_27037 | Anonymous | C1（i 自增在 Test 体）+ C6（loopvar 语义） |
| cockroach_4407 | WaitGroup | C2（RunWorker 参数闭包）+ C9（wg 内部状态未建模为内存） |
| kubernetes_13058 | WaitGroup | C2/C3（Until(c.processLoop) + config.Process 字段函数值）+ C9 |

## 3. 根因类定义与证据

**C1 Test 入口未种子（约 6 例）** — sites.go 仅 main/init 归属站点 0；TestXxx 函数体本身无站点，其中的访问（写侧/读侧）整体不可见。GoKer 全部内核以 TestXxx 为入口。
探针✓：moby_27037 原样 0 报；Test 改 main（go.mod go1.16）→ **检出**。
注意：M8 曾实验"Test 入口种子"，因 gost FP 爆炸回退——**该回退在新目标下应重新评估**。

**C2 函数值参数/字段间接调用不解析（约 11 例，最大类）** — callCallees 仅 StaticCallee + 去虚化 invoke；`f()`（f 为函数类型参数）、`phase.f()`（结构字段）、`doWorkPiece(piece)`、sync.Map.Range 回调等全部无调用边 → 被调函数体访问不可见。k8s 的 Until→JitterUntil→BackoffUntil 三层包装链是重灾区。

**C3 方法值接收者绑定（约 7 例，与 C2 重叠）** — `go Until(p.flushBackoffQCompleted, …)`、`c.callback` 等方法值（MakeClosure 绑定接收者）经参数传递后接收者丢失。即 M8-C 待办，亦是 quic send_stream FP 的同源基础设施。

**C4 接口动态类型流/存储字段接收者（约 5 例）** — 接口值经字段存储/类型断言/嵌入接口链流动后接收者绑定失败。与 quic FP③ 所需的 MakeInterface 动态类型流追踪同源。

**C5 同 spawn 站点多激活不配对（≥1 例）** — `go provider.LazyProvide()` 循环内方法 spawn 只建 1 个站点，10 个激活的跨激活访问对不被枚举。
探针✓：k8s_82550 改 main + go1.16 仍 0 报（sites=2，无克隆站点）。

**C6 loopvar 语言版本语义（2 例）** — GoKer 缺陷均为 pre-1.22 共享 loopvar；go1.22+ 每迭代新实例则非竞态。
探针✓：moby_27037 main + go1.16 检出、main + go1.23 0 报（语义正确）。无 go.mod 的 ad-hoc 加载默认语言版本需明确策略。cockroach_35501 检出系 &c.Name 取址路径，与按值捕获路径不同。

**C7 容器/返回值流根不一致（约 3 例）** — istio_16742（已知 R11 残留）、mux.es slice 元素流、workqueue Add→Get 流。

**C8 builtin delete 未建模为写（2 例）** — access.go 仅 MapUpdate 建写访问；SSA 中 `delete(m,k)` 是 builtin Call，未发射写 → etcd_9446 写侧整体缺失。代码核实✓。

**C9 WaitGroup 内部状态未建模为内存（2 例）** — Add 与 Wait 并发是 wg 内部计数的 data race；当前 wg 仅作 HB 事件源，其内部状态不是可检测内存位置。

**C10 整体结构读 vs 字段原子写重叠（1 例）** — `return c.stats`（整体读）与 atomic.AddUint64(&c.stats.Writes) 需字段重叠判定 + 原子/普通混用规则同时生效。

## 4. 关键结论

1. **当前漏报率 70%（strict）/ 73.1%（race-class）**，与"零漏报"目标差距极大；这不是调参问题，是基础设施缺口。
2. **FP 抑制机制正是 FN 来源**：M4-A 每调用新鲜度、M6 激活根、M8 回退的 Test 种子/多目标 union，都是为压误报做的"不 sound 或保守"取舍。新目标下这些取舍必须反转或降级为置信度分层。
3. **最大单一缺口是函数值流（C2/C3，约 11/19）**：参数/字段/方法值/库回调的间接调用解析。它与 quic FP 消除所需的动态类型流追踪是同一套基础设施——**召回与精度在此同向**。
4. 约 6 例可被"Test 入口种子 + builtin delete + loopvar 策略 + 同站点多激活"四个中小改动覆盖（quick win 层）；其余需函数值流/接口流/容器流重基础设施。
5. 零漏报与低误报在单一报告集上不可兼得（RacerD 哲学本身是故意不 sound）。可行架构 = **双层输出**：sound may 层（零漏报承诺，高召回高噪声）+ 高精度层（现有流水线，低噪声）；或单报告集 + 三档置信度，抑制一律降级为 low-confidence 而非丢弃。

## 5. 建议路线（M9，待用户确认）

- M9-B quick win 层：Test 入口种子（带测试变体隔离）+ builtin delete/append 写建模 + loopvar 版本策略 + 同 spawn 站点多激活配对。预期覆盖 ~6 例。
- M9-C 函数值流：参数/字段/方法值绑定 + 标准库高阶回调（sync.Map.Range 等）。预期覆盖 ~9 例（与 M9-B 重叠后累计 ~13）。
- M9-D 接口动态类型流 + 容器流补齐。累计 ~17。
- M9-E 抑制机制 soundness 审计 + 双层/置信度输出 + wg/Cond 内部状态。目标 race-class 26/26。
- 每阶段红线：自建内核/heldout 全绿保持；cockroach_35501 等真竞态不得因语义策略丢失；FP 率如实记录不设门禁。
- 性能预警：M8 实测 Test 种子使 gost 访问 3302→5447、多目标 union 使 HB 节点 4010→44380 超闸门。召回基础设施全开需同步扩预算/增量缓存，否则 OOM。