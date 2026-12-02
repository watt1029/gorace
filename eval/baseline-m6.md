# gorace M6 基线报告（R6 激活根扩展：同函数直接访问豁免 + 站点上下文对象身份护栏）

> 里程碑：M6。基线日期 2026-12-02。
> 分支：`feat/m6-activation-roots`（基 `f75c77a` = M5 合并 PR#4）。
> 前置：M5 已合入 master（`f75c77a`）。输入：`eval/heldout-analysis.md` R6 根因（激活根仅限 Alloc，Param/合成根上的跨激活假共享未抑制），用户已批准"开工"，R6 为主攻杠杆。

## 1. 结论

| 指标 | M5 | M6 | 变化 |
|---|---|---|---|
| 内核集（14 例标注口径） | TP=14 FP=0 FN=0 | **TP=14 FP=0 FN=0** | 保持 100% |
| heldout 留出集（35 例） | TP=21 FP=0 FN=0 | **TP=21 FP=0 FN=0** | 保持 100% |
| GoKer（103 例全量） | 7 例有报告，0 FP | **7 例有报告，0 FP** | strict 6/20、race-class 7/26 不变；cockroach#35501 真竞态保留 |
| gost（28.6K LOC） | 3 条，3/3 TP | **3 条，3/3 TP** | 保持，FP 率 0% |
| quic-go（v0.40.1） | 12 条 = 1 TP + 11 FP（FP 92%） | **8 条 = 1 TP + 7 FP（FP 88%）** | R6 消 4 条构造器/合成根 FP |
| **真实项目合并 FP 率** | 11/15 ≈ **73.3%** | 7/11 ≈ **63.6%** | ↓约 10pp，**仍未达 KPI <50%** |

**一句话**：M6 落地 R6 的两条 sound 子规则（R6a 同函数直接访问豁免、R6b 站点上下文对象身份护栏），把 quic-go 误报从 11 降到 7，受控测试集（heldout/内核/GoKer/gost）保持零误报零漏报。但**真实项目误报率 KPI（<50%，目标 ≤35%）仍未达标**——剩余 7 条 quic FP 的根因已逐条定位，全部落在比 R6 更深的架构级缺口（ginkgo 测试运行器执行建模、每迭代捕获、go 方法值锁键、站点级跨二进制隔离），属 M7 范畴。本轮如实暴露缺口，不粉饰。

## 2. 本轮提交链（新→旧）

```
2fd09a8 [chore] M6-R6b：移除调试输出，site_resolve.go 定稿
c90f223 [fix]   M6-R6b：对象身份护栏只比较根身份，忽略字段路径
c1a071c [feat]  M6-R6b：站点上下文对象身份护栏（site_resolve.go）
87f27db [feat]  M6-R6a：同函数直接访问的激活内局部对象免逃逸豁免
f75c77a Merge pull request #4 (M5)
```

## 3. 实现要点

### 3.1 R6a — 同函数直接访问的激活内局部对象免逃逸豁免（`fresh.go`）

`activationLocalSkip` 增 `sameFDirect` 分支：当两条访问都**直接写在函数 F 自身体内**（`a.Fn == b.Fn == al.Parent()`）且根是 F 内的 `Alloc` 时，二者各运行在 F 的独立激活中、触碰各自的局部实例；即便该实例逃逸到共享存储，也免逃逸豁免——因为逃逸别名上的访问是别的指令/函数，会构成别的配对，不会漏掉真竞态。

消除 quic 3 条：`newDestConnID`、`slicelit`、`conn_id_manager` front。quic 12→9。

### 3.2 R6b — 站点上下文对象身份护栏（新文件 `site_resolve.go`）

判定阶段对配对做"对象身份"护栏：

- `resolveAt(v, s)`：把值解析到带创建站点标签的身份键 `posID@site`。形参/自由变量按**相容调用点**过滤绑定链（`paramCtx`/`freeCtx`，相容 = `hasSite(caller, s)` 或 `parent[s] ∈ funcSites[caller]`）；指针加载穿透 paramCell/spill cell 转发到实参指向物；Call 结果有限回传到构造器 return Alloc；`visiting` 环截断防递归。
- `siteDisjoint(a, b, sa, sb, sr)`：两侧都**完全具体化**（每键含 `@`）且**根身份**不相交 → 抑制。
- `rootIdentity()`：只截取 `posID@site` 根身份比较，忽略 `.N` 字段路径——避免把同一实例的"整体访问 vs 字段访问"误判为不相交。

消除 quic 1 条：gomock 合成 `crypto_setup.go:601`。quic 9→8。transport 真竞态保留。

### 3.3 踩坑与修复（如实记录）

1. **Call 回传无 visiting 守卫 → 栈溢出**：构造器链回传引入环，加 `visiting` 截断。
2. **siteDisjoint 按完整 Loc 键（含字段路径）比较 → 吞真竞态**：cockroach#35501 / kernel03 / h29 被误抑制。改为 `rootIdentity()` 只比根身份 + UnOp MUL 穿透 spill cell 转发，受控集恢复 100%。
3. **跨二进制函数级归属（`binary.go`）→ 无效，已回退**：`populateConfig` 是被 client/server 共享的库函数，函数级二进制标签恒相交，对 `SupportedVersions` FP 无效。需站点级二进制归属（更深），已删除避免无效复杂度。

## 4. 受控集回归（全绿）

- 内核：`go run ./eval testdata/kernels` → precision=100% recall=100%（14/14）。
- heldout：`go run ./eval testdata/heldout` → precision=100% recall=100%（21/21）。
- GoKer：`bash eval/goker_regress.sh` → 7 例有报告，全部为真竞态（etcd#4876/#8194、grpc#1748、kubernetes#77796/#80284/#89164、cockroach#35501），0 FP。
- gost：3 条全 TP。

## 5. quic-go 剩余 8 条逐条标注（1 TP + 7 FP）

| # | 位置 | 判定 | 根因（M7 候选） |
|---|---|---|---|
| 1 | config.go:70 ↔ interop/client/main.go:110（SupportedVersions） | FP | 跨二进制：库函数被 client/server 共享，需**站点级**二进制归属 |
| 2 | conn_id_generator.go:117 ↔ 122 | FP | 构造器根：`resolveAt` 空链，ginkgo/方法值调用图站点传播不全 |
| 3 | frame_sorter.go:221 ↔ 227 | FP | 同上，构造器根空链 |
| 4 | http3/roundtrip.go:192 ↔ 288 | FP | 构造器根（ra 空、rb=@174~.12） |
| 5 | integrationtests/self/cancelation_test.go:605 ↔ 616（err） | FP | 每迭代捕获（机制 3 未实现） |
| 6 | integrationtests/self/self_suite_test.go:179 ↔ 180（complit.17） | FP | 构造器根空链：`getQuicConfig` 的 conf 形参 spill cell + ginkgo It 体经反射运行器执行，站点不相容 |
| 7 | send_stream.go:323 ↔ 351 | FP | 锁键不一致：go 方法值接收者绑定（M6-B 未做） |
| 8 | transport.go:469 ↔ 487 | **TP** | 源码自认 racy，保留 |

### 5.1 构造器根空链的根因（已 SSA 级定位）

`getQuicConfig(conf)` 的 `conf` 形参因被重新赋值（`conf = conf.Clone()`）spill 到局部 Alloc cell，访问经 `FieldAddr(UnOp MUL(cell))`。`resolveParamAt(conf, site=196)` 有 146 条绑定，但调用方全是 ginkgo `It` 体闭包（`self_test.init$10$1` 等），`hasSite(caller, 196)=false`、`parent=-1`——**ginkgo It 体经反射运行器执行，gorace 静态调用图无法把 It 体执行站点与被调函数站点关联**，相容性过滤后绑定链为空。

这与 R10b（`testing.t.Run`）同类，但 ginkgo 的 `It/Describe/Context` 体类型与运行器更复杂，且 It 体默认顺序执行（需 HB 边而非并发 spawn），属 M7 的库中介执行建模扩展。

## 6. KPI 数学与缺口

- 真实项目合并：TP = gost 3 + quic 1 = 4；FP = quic 7。FP 率 = 7/11 ≈ **63.6%**。
- 要 <50% 需 FP ≤ 3，即再消 ≥ 4 条 quic FP。
- 剩余 7 FP 的根因（§5）全部是 M7 架构级：ginkgo 执行建模（#2/#3/#4/#6，4 条）、每迭代捕获（#5）、go 方法值锁键（#7）、站点级跨二进制（#1）。**其中 ginkgo 执行建模是最大杠杆（一次可消 4 条），是 M7 主攻方向。**

## 7. 已验证死路（避免 M7 重蹈）

1. 跨二进制**函数级**归属（库函数共享，恒相交，无效，已回退）。
2. `resolveAt` 无 Call 回传（构造器链止于 Call 结果，消不了额外 FP）。
3. `resolveAt` Call 回传无 visiting 守卫（栈溢出）。
4. `siteDisjoint` 按完整 Loc 键比较（吞 cockroach#35501/kernel03/h29，已改根身份比较）。
5. M5 宽 spill-cell 转发（gost 3→12 / quic 13→22，已回退）。

## 8. 复现命令

```bash
export PATH=/opt/go/bin:$PATH GOFLAGS=-mod=mod GOTOOLCHAIN=local GOPROXY=https://goproxy.cn,direct
go build -o /tmp/gorace-m6 ./cmd/gorace
go run ./eval testdata/kernels        # 14/14
go run ./eval testdata/heldout        # 21/21（运行后 git checkout -- eval/baseline-m1.json）
bash eval/goker_regress.sh /tmp/gorace-m6 /tmp/gobench/gobench /tmp/goker-m6.txt   # 7 报 0FP
/tmp/gorace-m6 /tmp/gost              # 3 TP
/tmp/gorace-m6 /tmp/quic-go           # 8 = 1TP + 7FP
```