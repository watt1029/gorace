# [feat] M5：defer 建模 + 多实例自配对 + 库中介 spawn + 去虚化 + 容器流 + 报告确定性

## 目标

按已批准的 `eval/heldout-analysis.md` 修复顺序（P0→P1→P2），消掉 heldout 留出集与真实仓库暴露的 FP/FN 根因（R1–R12）。核心 KPI 仍是**真实项目误报率**（≤35%，硬上限 50%）。

本轮交付 P0 全部 + P1 全部，P2 中 R10d/R11（部分）作为红利提前落地；R6/R12 按计划"先记账"未做。**受控测试集做到零误报零漏报；真实项目 KPI 在 quic-go 上未达标，缺口如实记录并给出 M6 主攻方向。**

## 主要改动（按提交）

### P0（`eb4dda9`）
- `sync.go`：`buildSyncIndex` 增 `*ssa.Defer` 分支（wg.Done/Wait、close、Unlock/RUnlock）；`SyncEvent.Deferred`，defer 事件 HB 源 = 函数激活全部节点；defer Unlock 在 lockset 出口摘要释放。
- `detect.go`：`protected` 改"同键即保护，含写时只要一方 Exclusive"。
- `hb.go`：init 节点 → `entryKey(0)` → 站点 0 全部非 init 节点。
- `detect.go`：`dedupeIssues` 按 (A 位置+读写, B 位置+读写) 去重 + 确定性排序。
- `testdata/kernels/26,27/expect.json`：races 0→1（原标注错误，`go run -race` 3/3 触发）。

### R9 多实例 + 自配对（`a4027f4`）
- `sites.go`：多实例标记传播 + k=2 克隆。
- `detect.go`：`selfInstanceRace` 单写指令同 spawn 两实例自配对；三重护栏（元素折叠 `.*` 不自配对、同激活初始化写跳过、fresh/activation/HB/锁）。

### R4 / R4b（`faeb584` / `66972cd`）
- `hb.go`：`perIterFresh` 每迭代新鲜度豁免（go1.22 range 语义）；循环内 spawn 的调用方链循环外写补边（消 cockroach_6181）。

### R10a atomic + 形参 cell 转发（`4c21543`）
- `access.go`：sync/atomic 函数式/方法式识别，`Access.Atomic`；原子-原子不竞态、原子-普通混用竞态。
- `roots.go`：形参 spill cell 指针加载经自由变量/绑定链转发到实参指向物。

### R10b AfterFunc / t.Run（`9961dc8`）
- `sites.go`：`afterFuncCallee`、`tRunCallee`（方法调用回调在 Args[2]）、`callsParallel`。

### R10c 单实现去虚化（`c93549b`，新文件 `devirt.go`）
- `buildInvokeTargets`/`uniqueImpl`：prog.RuntimeTypes 中实现接口方法的具体方法恰好唯一且在目标包内 → 解析 IsInvoke。多实现不解析。
- `hb.go`/`sync.go`/`lockset.go`/`run.go`：threading invoke map。

### R10d select + Once 跨实例 + 字段中转闭包（`aa50dc9`）
- `sync.go`：select 接收（`v.Blocking` 判定 / `selectCaseBlock` 定位分支体）。
- `hb.go`：Once 回调体先于所有 Do 返回 + `onceBody` 全局单次豁免。
- `roots.go`：`storedCallee` 经字段/全局中转的闭包调用解析（同类型同字段唯一闭包回退）。

### R11 部分：chan/map 元素流（`4dc5d01`）
- `roots.go`：`chanSends`/`mapStores` 接收值/range 值 = 全部 send/存入值根并集；spill cell 转发限定 `isFlowValue` + `sentCell`；`chanLocs` 多层 spill 对称穿透到不动点。

### R5 块可达性（`45e14ff`）
- `hb.go`：`instrBefore` 增"块可达性"判据（x 不在环上且 y 从 x 可达 ⇒ x 先于 y）+ `blockReaches` 缓存。消 quic http3/client.go:122 分支写 FP。

### 报告确定性（`c42e3b7`）
- `roots.go`：新增 `sortedFuncs`；roots/sites/access/lockset/sync/devirt 所有索引构建按函数 RelString+Pos 稳定迭代；devirt runtime 类型集排序。消除 `resolve` 环截断+记忆化对 map 迭代序的依赖 → quic 报告集合跨运行完全一致。

### 测试导入（`db319c7`）
- `testdata/heldout/h01–h35`（35 例独立 module + expect.json）、`eval/gen_heldout.py`、`eval/heldout-analysis.md`。

## 结果

| 指标 | M4 | M5 |
|---|---|---|
| 内核集 | 28 例 TP=12 FP=0 FN=0 | **14 例标注口径 TP=14 FP=0 FN=0**（100%/100%） |
| heldout（35 例） | TP=16 FP=7 FN=5 | **TP=21 FP=0 FN=0**（100%/100%） |
| GoKer 103 例 | 9 例有报告 | **7 例有报告，0 FP**（strict 6/20，race-class 7/26） |
| gost | 3 条 3/3 TP | **3 条 3/3 TP**（FP 0%） |
| quic-go v0.40.1 | 未标注 | **12 条 = 1 TP + 11 FP**（FP 92%） |
| 报告确定性 | site id 不稳定 | **集合跨运行一致** |

### GoKer
检出 etcd_4876/8194、grpc_1748、kubernetes_77796/80284/89164（Data race，strict 6/20）+ cockroach_35501（Anonymous function，loopvar 真竞态）。cockroach_6181（RWR deadlock，M4 唯一 GoKer FP）经 R4b 消除。**FP=0**。仍漏报 istio_16742（R11 容器/返回值流）。

### quic-go 12 条逐条标注（1 TP + 11 FP）

| 报告 | 位置 | 判定 | 根因 |
|---|---|---|---|
| tr~.23 | transport.go:487↔469 | **TP** | 源码自认 racy：原子标志下 chan 字段写/读竞争 |
| SupportedVersions | interop/client/main.go:110↔config.go:70 | FP | 跨二进制全局（独立 main 包） |
| front | conn_id_manager.go:153↔154 | FP | R12 单协程所有权 + 跨激活 |
| connIDGenerator | conn_id_generator.go:117↔122 | FP | R6 每调用局部跨激活 |
| newDestConnID | connection.go:1069↔1075 | FP | R6 每调用局部 |
| str~.3~.0~.* | frame_sorter.go:227↔221 | FP | R12 持锁独占 + 跨测试 |
| rt~.12 | http3/roundtrip.go:192↔288 | FP | R6 跨激活合成根 |
| err | cancelation_test.go:616↔605 | FP | R4/R6 每迭代捕获 |
| complit.17 | self_suite_test.go:179↔180 | FP | R6 每调用 Clone |
| synth(gomock) | mocks/crypto_setup.go:601↔601 | FP | R6 跨激活 + 同语句读写 |
| str~.2 | send_stream.go:323↔351 | FP | 锁键不一致（go 方法值接收者绑定失败） |
| slicelit.* | server_test.go:586:70↔586:73 | FP | R9 每激活字面量护栏缺口 |

## 真实项目误报率（KPI，如实）

合并 gost+quic：TP=4，FP=11，**FP 率 ≈ 73%，未达 KPI（<50%）**。gost 单独 0%，quic 单独 92%。

11 条 FP 几乎全部落在批准计划 §5 **P2「大改，先记账」** 的 R6（合成参数/类型根跨激活假共享，6 条）与 R12（单协程所有权，2 条），外加跨二进制全局、每迭代捕获、R9 字面量护栏各 1。**这是按批准范围交付 P0+P1 的预期内已知限制，不是回归。**

**M6 主攻（KPI 杠杆）**：① R6 激活根扩到 Param/类型断言根（预计消 quic 6+ 条，是降到 <50% 的关键）；② go/接口方法值接收者绑定补全（锁键一致性）；③ R12 run-loop 独占对象识别（架构级，需拍板）；④ 跨二进制全局隔离；⑤ R11 容器/返回值流（istio FN）。

## 一个试过但回退的改动

R11 把 spill cell 转发放宽到全部指针 cell（heap Alloc/UnOp MUL/MakeInterface）可再消 1 例 FN，但 **gost 3→12、quic 13→22**（每调用对象经参数并集跨激活假共享），违背 KPI，已回退。窄规则 `sentCell` 覆盖 h29 且无 FP 泛滥。

## 验证

```bash
go vet ./...
go build -o /tmp/gorace-m5 ./cmd/gorace
go run ./eval testdata/kernels        # 14 例 100%/100%
go run ./eval testdata/heldout        # 35 例 TP=21 FP=0 FN=0
bash eval/goker_regress.sh /tmp/gorace-m5 <gobench-root> out   # 7 报 0 FP
/tmp/gorace-m5 <gost>                 # 3 issue
/tmp/gorace-m5 <quic-go v0.40.1>      # 12 issue，连续 3 次集合一致
```

Go 1.23.0 / x/tools v0.22.0。

## 已知限制（写入 eval/baseline-m5.md §7）

- R6 激活规则只对 `*ssa.Alloc` 根生效，Param/类型断言/合成根仍跨激活假共享（quic 主要 FP 源）。
- R12 单协程所有权未建模（run-loop 独占对象跨测试配对）。
- go/接口方法值接收者绑定不全 → 锁键一侧合成一侧具体，共同锁判定失效。
- 不同 main 包的全局未隔离（跨二进制配对）。
- defer/间接逃逸经同步调用塞入全局容器、函数值/接口间接调用同步子树、sync.Pool、buffered 队列多方偏序仍是保守盲区。

## 提交内容

- `internal/analyze/`：sync.go、hb.go、detect.go、sites.go、lockset.go、roots.go、access.go、types.go、fresh.go、run.go + 新增 devirt.go
- `testdata/kernels/26,27/expect.json`：标注修正
- `testdata/heldout/`（新，35 例）、`eval/gen_heldout.py`（新）、`eval/heldout-analysis.md`（新）
- `eval/baseline-m5.md`（新）：M5 基线 + quic 12 条逐条标注 + KPI 缺口分析