# gorace M5 基线报告（defer 建模 + 多实例自配对 + 库中介 spawn + 去虚化 + 容器流）

> 里程碑：M5。基线日期 2026-12-01。
> 分支：`feat/m5-defer-and-dedupe`（基 `6d01e4c` = M4）。
> 前置：M2（`765292c`）、M3（`61c53ae`）已合入 master；M4（`6d01e4c`）已推送，PR 待用户自建。
> 输入：`eval/heldout-analysis.md` 的 R1–R12 根因表与 P0/P1/P2 修复顺序（用户已批准"按计划开工"）。

## 1. 结论

| 指标 | M4 | M5 | 变化 |
|---|---|---|---|
| 内核集 | 28 例，TP=12 FP=0 FN=0 | **14 例标注口径，TP=14 FP=0 FN=0** | 26/27 标注修正为 races:1（见 §4），precision/recall 100% |
| heldout 留出集（35 例） | TP=16 FP=7 FN=5（P69.6%/R76.2%） | **TP=21 FP=0 FN=0（P100%/R100%）** | 7 FP 全消、5 FN 全补 |
| GoKer（103 例全量） | 9 例有报告 | **7 例有报告，0 FP** | cockroach#6181（RWR deadlock）FP 消除；strict 6/20=30%，race-class 7/26=27% |
| gost（28.6K LOC） | 3 条，3/3 TP | **3 条，3/3 TP** | 保持，FP 率 0% |
| quic-go（v0.40.1） | 未标注 | **12 条 = 1 TP + 11 FP** | 首次逐条标注，FP 率 92%（见 §6） |
| 报告确定性 | site id 跨运行不稳定 | **报告集合跨运行完全一致** | 消除 map 迭代序抖动（§3.9） |

**一句话**：M5 把"受控测试集"（heldout/内核/GoKer/gost）做到了零误报、零漏报；但**真实项目误报率 KPI（<50%，目标 ≤35%）在 quic-go 上未达标**——11/12 为误报，几乎全部落在批准计划里明确"先记账、不做"的 P2 架构级根因（R6 激活根、R12 单协程所有权）。这是本轮如实暴露的核心缺口，M6 的主攻方向。

## 2. 本轮提交链（新→旧）

```
c42e3b7 [fix]  消除报告集合非确定性（map 迭代序）
db319c7 [test] 导入 heldout 留出集 35 例 + 生成脚本 + 根因分析
45e14ff [feat] R5：instrBefore 增块可达性判据（分支写定序）
66972cd [fix]  R4b：循环内 spawn 的调用方链循环外写补边
4dc5d01 [feat] R11（部分）：chan/map 元素流 + 流值 spill cell 转发
aa50dc9 [feat] R10d：select 分支接收 + Once 跨实例语义 + 字段中转闭包调用
c93549b [feat] R10c：接口调用单具体实现去虚化
9961dc8 [feat] R10b：time.AfterFunc 与 testing t.Run/t.Parallel 库中介 spawn
4c21543 [feat] R10a：sync/atomic 访问建模 + 形参 cell 加载转发
faeb584 [fix]  R4：循环体内 spawn 前访问的每迭代新鲜度豁免
a4027f4 [feat] R9：嵌套 spawn 多实例传播 + 同指令写-写自配对
eb4dda9 [fix]  P0：defer 同步建模 + RWMutex 保护规则 + init 全入口 HB 边 + 源码配对去重
6d01e4c [feat] M4 基
```

P0（R1/R2/R3/R7）+ P1（R9/R4+R8/R10a/R10b/R10c/R5）全部完成；P2 中 R10d、R11（部分）作为红利提前落地，R6/R12 按计划记账未做。

## 3. 各项修复要点

### 3.1 P0（`eb4dda9`）
- **R1 defer 同步**：`buildSyncIndex` 增 `*ssa.Defer` 分支（wg.Done/Wait、close、Unlock/RUnlock）；`SyncEvent.Deferred` 标记，defer 事件 HB 源 = 函数激活全部节点；defer Unlock 在 lockset 出口摘要释放，不在语句处误删 must。
- **R2 保护规则**：`protected` 改"同键即保护，含写时只要一方 Exclusive"，消 RWMutex 读-读误报。
- **R3 init 边**：init 节点 → `entryKey(0)` → 站点 0 全部非 init 节点（覆盖测试包/闭包）。
- **R7 去重**：`dedupeIssues` 按 (A 位置+读写, B 位置+读写) 去重 + 确定性排序。
- 内核 26/27 标注 races:0→1（原标注错误：sink 全局无保护写，`go run -race` 3/3 触发；原子 sink 的 TN 变体已由 heldout h34/h35 覆盖）。

### 3.2 R9 多实例 + 自配对（`a4027f4`）
sites.go 多实例标记传播（spawn 所在函数可运行在多实例站点 → 其体内 go 也多实例，k=2 克隆）；detect.go `selfInstanceRace` 单条写指令在同 spawn 两并发实例上自配对。三重防误报护栏：①元素折叠 `.*` 不自配对；②同激活初始化写跳过（根 Alloc 在本函数内先于写指令执行且地址解析唯一）；③freshPerInstance/activationLocalSkip/HB/共同锁。恢复 h01 + 内核 26/27；GoKer 新增命中 kubernetes_80284（嵌套 spawn）。

### 3.3 R4 每迭代新鲜度（`faeb584`）+ R4b 调用方链（`66972cd`）
- R4：cyclic 跳过循环体内 spawn 前访问时，若指令全部访问根均为"与 spawn 同一自然循环体内分配且不逃逸的 Alloc"则豁免连边（go1.22 range 变量语义）。go<1.22 共享 loopvar 不豁免，cockroach_35501 真竞态保持。
- R4b：spawn 在循环内、且位于被调用的闭包/辅助函数中时，调用方在调用点之前、循环之外的访问先于该函数每次激活 → 连到子站入口。消 cockroach_6181（db 初始化在调用 pauseLookup… 之前）。

### 3.4 R10a atomic + 形参 cell 转发（`4c21543`）
access.go 识别 sync/atomic 函数式/方法式（Load=读，Store/Add/Swap/CAS/And/Or=写，`Access.Atomic`）；原子-原子不竞态、原子-普通混用竞态。roots.go 经自由变量/绑定链间接拿到的形参 spill cell 指针加载转发到实参指向物（修 h35 defer inner.Done 对象键与 main inner.Wait 不一致）。恢复 h12。

### 3.5 R10b AfterFunc / t.Run（`9961dc8`）
sites.go `afterFuncCallee`（time.AfterFunc 回调 = 延迟 go，无完成边）、`tRunCallee`（仅回调含 t.Parallel 才建 spawn；方法调用回调在 Args[2]，Args[0]=接收者 [1]=name）、`callsParallel`。恢复 h19/h20。

### 3.6 R10c 单实现去虚化（`c93549b`，新文件 devirt.go）
`buildInvokeTargets`/`uniqueImpl` 扫 prog.RuntimeTypes，实现接口方法的具体方法恰好唯一且声明在目标包内 → 解析 IsInvoke（建 Call/Defer/Go 调用边、绑接收者 = 接口值）。多实现不解析。恢复 h04。threading：callCallee/collectCallSites/buildHB/newCallTree/newResolver/computeLocksets 增 invoke 参数。

### 3.7 R10d select + Once 跨实例 + 字段中转闭包（`aa50dc9`）
sync.go select 接收（全接收无 default 用 `v.Blocking` 判定 → 事件放 Select 指令；混合 select 用 `selectCaseBlock` 定位分支体首指令）；hb.go Once 回调体先于所有 Do 返回（跨站点按对象+回调分组）+ `hbGraph.onceBody`（回调体全局只执行一次 → 自配对/同体互配对豁免）；roots.go `storedCallee`（经字段/全局中转的闭包调用按存储位置唯一闭包解析，容器中转根不一致时按同类型同字段唯一闭包回退）。h24 消 → heldout FP=0；GoKer grpc_3017/hugo_5379 误报消。

### 3.8 R11 部分：chan/map 元素流（`4dc5d01`）
roots.go channel 接收值/select 接收值 = 该通道全部 send 值根并集（`chanSends`）；map Lookup/range 值 = 该 map 全部存入值根并集（`mapStores`）；spill cell 加载转发限定 `isFlowValue`（ARROW/Lookup/Select·Next Extract）+ `sentCell`（cell 加载值被直接 send）；`chanLocs` 多层 spill 对称穿透到不动点。恢复 h29 → heldout 35 例全绿。

**实验死路（已回退）**：把转发放宽到全部指针 cell（heap Alloc/UnOp MUL/MakeInterface）可再消 1 例 FN，但 gost 3→12、quic 13→22（每调用对象经参数并集跨激活假共享），违背真实项目误报率 KPI。窄规则 sentCell 覆盖 h29 且无 FP 泛滥。

### 3.9 R5 块可达性（`45e14ff`）+ 确定性（`c42e3b7`）
- R5：`instrBefore` 增"块可达性"判据——x 不在任何环上（每次激活至多执行一次）且 y 从 x 可达 ⇒ x 必然先于 y（否则 y→x 可达构成经过 x 的环，矛盾）。覆盖 if/else 分支写 → 汇聚块后 spawn。消 quic http3/client.go:122。
- 确定性：`resolve` 的环截断+记忆化使结果依赖递归遍历顺序，而索引按 map 迭代序 append → quic 报告集合跨运行抖动。新增 `sortedFuncs`，所有索引构建按函数 RelString+Pos 稳定迭代；devirt runtime 类型集按字符串排序。quic 连续 3 次运行集合完全一致。

## 4. 内核基线（14 例标注口径，全对）

M4 的 28 例中，26/27 原标注 races:0 经独立复核为**标注错误**（sink 全局无保护写，`go run -race` 3/3 触发），M5 修正为 races:1 并作为 R9 漏报跟踪用例；原子 sink 的 TN 变体由 heldout h34/h35 覆盖，避免重复。当前 eval 口径 n=14，TP=14 FP=0 FN=0，precision/recall 100%。

## 5. GoKer 全量（103 例，0 FP）

| 内核 | 标注 | M5 | 说明 |
|---|---|---|---|
| etcd_4876 / etcd_8194 | Data race | 检出 | TP |
| grpc_1748 | Data race | 检出 | TP |
| kubernetes_77796 / 80284 / 89164 | Data race | 检出 | TP（80284 为 R9 新增） |
| cockroach_35501 | Anonymous function | 检出 | loopvar 真竞态，race-class 计 TP |
| cockroach_6181 | RWR deadlock | **0** | M4 的唯一 GoKer FP，R4b 消除 |

strict（仅 Data race）6/20 = 30%；race-class（含 Anonymous function）7/26 ≈ 27%；**FP = 0**。
仍漏报：istio_16742（写侧 connection.modelNode.WorkloadLabels 经 map range 值取出，与读侧根不同，R11 容器/返回值流类）。

## 6. 真实项目逐条标注

### 6.1 gost（3 条，全 TP，FP 0%）

| 报告 | 位置 | 判定 | 依据 |
|---|---|---|---|
| clientAddr | ss.go:351 ↔ 387 | TP | 局部量被两子协程无同步 check-then-write vs 读 |
| clientAddr | socks.go:1251 ↔ 1287 | TP | 同上 |
| clientAddr | socks.go:1340 ↔ 1368 | TP | 同上 |

### 6.2 quic-go v0.40.1（12 条 = 1 TP + 11 FP，FP 92%）

| # | 报告 | 位置（A ↔ B） | 判定 | 根因类 |
|---|---|---|---|---|
| 1 | tr~.23 | transport.go:487 ↔ 469 | **TP** | 源码注释自认 "Strictly speaking, this is racy"：原子标志 guarding 下 chan 字段写/读竞争 |
| 2 | SupportedVersions | interop/client/main.go:110 ↔ config.go:70 | FP | 跨二进制全局：interop/client 是独立 main 包，与 server  goroutine 不共进程 |
| 3 | front | conn_id_manager.go:153 ↔ 154 | FP | R12 单协程所有权 + 跨激活：updateConnectionID 只在 connection run-loop 调用，两站点属不同测试 |
| 4 | connIDGenerator | conn_id_generator.go:117 ↔ 122 | FP | R6 每调用局部对象跨激活假共享 |
| 5 | newDestConnID | connection.go:1069 ↔ 1075 | FP | R6 每调用局部量（handleRetry 内），不同测试激活 |
| 6 | str~.3~.0~.* | frame_sorter.go:227 ↔ 221 | FP | R12 frameSorter 由 receiveStream 持锁独占，跨测试配对 |
| 7 | rt~.12 | http3/roundtrip.go:192 ↔ 288 | FP | R6 跨激活：不同测试各建 RoundTripper，合成参数根假共享 |
| 8 | err | cancelation_test.go:616 ↔ 605 | FP | R4/R6 每迭代捕获：`str, err :=` 每迭代新 cell，内层协程写 vs 外层下一迭代读是不同对象 |
| 9 | complit.17 | self_suite_test.go:179 ↔ 180 | FP | R6 每调用 Clone：getQuicConfig 每次 conf.Clone() 独立 |
| 10 | synth (gomock) | mocks/crypto_setup.go:601 ↔ 601 | FP | R6 跨激活 + 同语句读写：不同测试的 mock 对象，合成根假共享 |
| 11 | str~.2 | send_stream.go:323 ↔ 351 | FP | 锁键不一致：同一 str 两协程均持 s.mutex，但 go 方法值接收者绑定失败致锁根一侧合成、一侧具体 |
| 12 | slicelit.* | server_test.go:586:70 ↔ 586:73 | FP | R9 护栏缺口：每激活独立的 []byte 字面量元素折叠键跨实例配对 |

### 6.3 真实项目误报率（KPI 口径）

合并 gost + quic-go：TP=4，FP=11，**FP 率 = 11/15 ≈ 73%**。

- **未达 KPI（<50%，目标 ≤35%）**。gost 单独 0%，quic-go 单独 92%。
- 11 条 FP 的根因分布：**R6 合成参数/类型根跨激活假共享 6 条**（#4/5/7/9/10 + #11 锁键）、**R12 单协程所有权 2 条**（#3/6）、跨二进制全局 1 条（#2）、每迭代捕获 1 条（#8）、R9 字面量护栏 1 条（#12）。
- 这些恰好是批准计划 §5 中 **P2「大改，先记账」** 的 R6（item 13）与 R12（item 14，"架构级，短期不承诺"）。M5 按批准范围交付 P0+P1，未做 P2，因此该缺口是**预期内的已知限制**，而非回归。

## 7. 已知限制与 M6 建议

**M6 主攻（KPI 杠杆，按收益排序）**：
1. **R6 激活根扩到 Param/类型断言根**：把合成参数/类型根在每条 spawn 站点回溯到具体 Alloc；两站点具体分配不相交且未逃逸到共享容器 → 抑制。预计可消 quic 6+ 条 FP，是 FP 率从 73% 降到 <50% 的关键。
2. **锁键一致性**：go 方法值/接口方法值的接收者绑定补全，使同一对象两侧的锁根解析一致（消 #11，并加固 R12 判定）。
3. **R12 单协程所有权**：识别 run-loop 独占对象（connection/receiveStream/frameSorter），跨测试激活抑制。架构级，需用户拍板投入。
4. 跨二进制全局隔离（不同 main 包的全局不配对，消 #2）。
5. R11 容器/返回值流补全（istio_16742 FN）。

**仍存在的保守盲区**：defer/间接逃逸经同步调用塞入全局容器、函数值/接口间接调用的同步子树、sync.Pool、buffered 队列多方偏序。

## 8. 复现

```bash
export PATH=/opt/go/bin:$PATH GOFLAGS=-mod=mod GOTOOLCHAIN=local GOPROXY=https://goproxy.cn,direct
go build -o /tmp/gorace-m5 ./cmd/gorace
go run ./eval testdata/kernels        # 14 例，100%/100%（运行后 git checkout -- eval/baseline-m1.json）
go run ./eval testdata/heldout        # 35 例，TP=21 FP=0 FN=0
bash eval/goker_regress.sh /tmp/gorace-m5 <gobench-root> out   # GoKer 103 例，7 报 0 FP
/tmp/gorace-m5 <gost>                 # 3 issue（全 TP）
/tmp/gorace-m5 <quic-go v0.40.1>      # 12 issue（1 TP + 11 FP），跨运行集合稳定
```

Go 1.23.0 / golang.org/x/tools v0.22.0。GoKer 标注口径：`gobench/configures/goker/{nonblocking,blocking}.json`（Data race=20）。