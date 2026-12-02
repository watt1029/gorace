# gorace M7 基线报告（R6-e 绑定站点限制护栏）

> 里程碑：M7。基线日期 2026-12-02。
> 分支：`feat/m7-ginkgo-activation`（基 `bbf0ba5` = M6）。
> 前置：M6 已推送（远程 `feat/m6-activation-roots`，PR 待用户自建/合并）。输入：M6 剩余 quic 7FP 的根因表，用户批准"搞定 M7"，主攻构造器根 FP 达 KPI。

## 1. 结论

| 指标 | M6 | M7 | 变化 |
|---|---|---|---|
| 内核集（14 例标注口径） | TP=14 FP=0 FN=0 | **TP=14 FP=0 FN=0** | 保持 100% |
| heldout 留出集（35 例） | TP=21 FP=0 FN=0 | **TP=21 FP=0 FN=0** | 保持 100% |
| GoKer（103 例全量） | 7 例有报告，0 FP | **7 例有报告，0 FP** | strict 6/20、race-class 7/26 不变 |
| gost（28.6K LOC） | 3 条，3/3 TP | **3 条，3/3 TP** | 保持，FP 率 0% |
| quic-go（v0.40.1） | 8 条 = 1 TP + 7 FP | **6 条 = 1 TP + 5 FP** | R6-e 消 2 条构造器根 FP |
| **真实项目合并 FP 率** | 7/11 ≈ **63.6%** | 5/9 ≈ **55.6%** | ↓约 8pp，**仍未达 KPI <50%** |

**一句话**：M7 落地 R6-e（绑定站点限制护栏），把 quic-go 误报从 7 降到 5，受控测试集保持零误报零漏报。但**真实项目误报率 KPI（<50%，目标 ≤35%）仍未达标**。本轮系统性验证了剩余 5 条 FP 的全部攻坚路径（ginkgo 体 spawn 建模、创建者站点限制、创建者实例区分、站点级跨二进制隔离），确认它们都依赖 gorace 当前缺失的**调用图完备性 + 上下文敏感对象身份**基础设施，属 M8 范畴。如实记录每条死路的证据，不粉饰、不为凑数引入不 sound 的抑制。

## 2. 本轮提交链（新→旧）

```
acd9836 [feat] M7-R6e：绑定站点限制护栏（rootBindingSites/bindingSiteDisjoint）
bbf0ba5 [docs] M6：baseline-m6 + pr-body-m6
```

## 3. 实现要点：R6-e 绑定站点限制（`site_resolve.go` + `detect.go`）

**核心思想**：一个具体对象根 rt 只能经有限途径到达函数 f——
1. f 作为 spawn 入口（`go f(rt)`）的站点；
2. 把 rt（或其别名）作为实参绑定到 f 形参的调用方 `cb.caller` 的运行站点（同步调用传播调用方站点，经中间函数转手时 funcSites 已传递包含）；
3. rt 在 f 内创建（f 是创建者）或经自由变量捕获 → f 自身站点。

`rootBindingSites(rt, f)` 计算这个"存活站点上界"。`bindingSiteDisjoint` 把配对两条访问的站点限制到各自存活集合后，若不再存在并行站点对 → 抑制跨激活假共享。

**典型消除**：ginkgo 各测试各自 new 对象、共用库函数（getQuicConfig / RoundTripper 构造器）在不同测试站点被调，某个具体对象只由其中一个测试传入 → 限制后无并行站点对。消 quic `self_suite_test.go:179↔180`、`http3/roundtrip.go:192↔288` 2 条。

**健全性**：存活集合覆盖 rt 到达 f 的全部途径（同步绑定 + spawn + 创建/捕获），限制不会丢掉 rt 真正被访问的站点。仅对 Alloc 根生效（全局对象不经形参绑定，不受此护栏限制）。

**踩坑修复**：初版漏了"rt 在 f 内创建/捕获"的情形，导致 heldout h18（context-cancel-inflight）与 gost 第 3 条真竞态被误抑制（FN）。补上创建者/捕获者自身站点后，受控集恢复 100%。

## 4. 受控集回归（全绿）

- 内核：precision=100% recall=100%（14/14）。
- heldout：precision=100% recall=100%（21/21）。
- GoKer：7 例有报告，全部真竞态（etcd#4876/#8194、grpc#1748、kubernetes#77796/#80284/#89164、cockroach#35501），0 FP。
- gost：3 条全 TP。
- quic transport.go:469↔487 真竞态保留。

## 5. quic-go 剩余 6 条逐条标注（1 TP + 5 FP）

| # | 位置 | 判定 | 根因 / M8 攻坚方向 |
|---|---|---|---|
| 1 | config.go:70 ↔ interop/client/main.go:110（SupportedVersions） | FP | 跨二进制全局副本。R6-g 站点级 BFS 仅标记 6/357 站点（spawn 在多实现接口后，调用图不可达）→ 需**调用图完备** |
| 2 | conn_id_generator.go:117 ↔ 122 | FP | 根 Alloc 在多站点 helper 各构造实例，访问方法（RemoveAll/SetHandshakeComplete）不在创建者同步子树 → 需**站点标签身份解析** |
| 3 | frame_sorter.go:221 ↔ 227 | FP | 同 #2 |
| 4 | integrationtests/self/cancelation_test.go:605 ↔ 616（err） | FP | err 在循环体内 `:=` 声明，每迭代新实例（Go1.20 亦然），goroutine 捕获每迭代实例 → 需**循环体局部量捕获新鲜度** |
| 5 | send_stream.go:323 ↔ 351 | FP | go 方法值接收者绑定致锁键不一致 → 需 **M6-B 方法值接收者绑定** |
| 6 | transport.go:469 ↔ 487 | **TP** | 源码自认 racy，保留 |

## 6. 本轮验证的死路（证据，避免 M8 重蹈）

1. **ginkgo 体 spawn 建模**（`ginkgoCallee`+`ginkgoBody` 穿透变参切片提取 It/Describe/BeforeEach 体闭包）：把体建模为并发站点 → quic 爆到 526 条（全量）/95 条（仅 It 叶）。ginkgo Its 默认**顺序**执行，需顺序 HB 链而非并发 spawn，否则跨 It 共享全局 flooding。已回退。
2. **创建者站点限制 R6-d**（`creatorSiteSkip`，把访问站点限制到 funcSites[创建者]）：泛化版（允许 a.Fn≠b.Fn）使内核 recall 71%、gost 3→0（不 sound）；同函数版使内核 recall 85.7%（仍 FN）；加 funcSites[F]⊆funcSites[C] 子集检查后 sound 但对共享库函数恒不成立（无效）。已回退。
3. **创建者实例区分 R6-f**（`creatorInstanceDisjoint`+`escapesCrossSite`，按创建站点标签区分多站点 helper 实例）：sound（受控全绿）但 quic 不变——访问方法不在创建者 helper 的 reach 子树（方法由测试体调用，非创建者调用）。已回退。
4. **站点级跨二进制 R6-g**（`buildSiteBinary` 从 30 个 main BFS）：allFuncs=7297、adj=6153，但仅 6/357 站点获标签——quic spawn 多在多实现接口/闭包/方法值后，静态调用图不可达。已回退。

**共同根因**：剩余 FP 的消除都要求 (a) 完备的调用图（接口多实现去虚化、闭包/方法值中介 spawn 传播）与 (b) 上下文敏感的对象身份（按创建站点/绑定站点区分同一 Alloc 指令的不同实例）。这两项是 M8 的基础设施主攻方向。

## 7. KPI 数学与缺口

- 真实项目合并：TP = gost 3 + quic 1 = 4；FP = quic 5。FP 率 = 5/9 ≈ **55.6%**。
- 要 <50% 需 FP ≤ 3，即再消 ≥ 2 条 quic FP。
- 剩余 5 FP 全部依赖 M8 基础设施（§5/§6）。**调用图完备 + 站点标签身份解析**是最大杠杆：一旦 resolveParamAt 能经 ginkgo/多站点 helper 正确解析，#2/#3 构造器根与 #1 跨二进制可一并解决。

## 8. 复现命令

```bash
export PATH=/opt/go/bin:$PATH GOFLAGS=-mod=mod GOTOOLCHAIN=local GOPROXY=https://goproxy.cn,direct
go build -o /tmp/gorace-m7 ./cmd/gorace
go run ./eval testdata/kernels        # 14/14
go run ./eval testdata/heldout        # 21/21（运行后 git checkout -- eval/baseline-m1.json）
bash eval/goker_regress.sh /tmp/gorace-m7 /tmp/gobench/gobench /tmp/goker-m7.txt   # 7 报 0FP
/tmp/gorace-m7 /tmp/gost              # 3 TP
/tmp/gorace-m7 /tmp/quic-go           # 6 = 1TP + 5FP
```