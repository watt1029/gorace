# gorace M9 基线（零漏报转向）

> 日期：2026-12-08 ｜ 里程碑：M9-A 审计 + M9-B1 loopvar 策略 + M9-B quick win。
> 目标转向：用户批准"零漏报（soundness）优先，暂不压误报"。FP 率如实记录、不设门禁。

## 1. 漏报率进展（GoKer ground truth）

| 口径 | M8 | M9-B | 变化 |
|---|---|---|---|
| strict（Data race 20） | 6/20，FN 70% | **8/20，FN 60%** | +2 |
| race-class（26） | 7/26，FN 73.1% | **10/26，FN 61.5%** | +3 |
| 自建内核 14 | 14/14 | 14/14 | 无回归 |
| 留出集 21 | 21/21 | 21/21 | 无回归 |

新消漏报：etcd_9446（B3 delete 写）、istio_16742（B3 Range 读）、moby_27037（B2 Test 种子）。
丢失 TP 全部恢复：k8s_77796 / 89164（containsAt soundness 修复，见 §3）。

## 2. 本轮改动

- **M9-B1 loopvar 策略**（用户批准）：有 go.mod 尊重声明版本；无模块上下文 overlay 注入 go1.21 虚拟 go.mod（不写目标磁盘），强制旧共享 loopvar 语义。修复独立目录 module 模式加载失败 / GOPATH 模式新语义漏报 pre-1.22 真竞态。探针：moby_27037 独立目录 0→检出；go1.23 模块保持 0。
- **B2 Test 入口种子**：Test/Benchmark/Fuzz（签名 *testing.T/B/F）各获独立站点，不与 main 共享 site0（避免虚构 main↔test 顺序）。修复 Test 函数体访问整体不可见。
- **B3 builtin delete/clear 写 + Range 读**：SSA 中 delete/clear 是 builtin Call 而非 MapUpdate，此前写侧缺失；Range 遍历此前未建模读侧。
- **B4 inLoop 自然环计算**：旧实现沿 Idom 链找支配者回边，漏判 C 风格 for（回边来自 incr 块，不在循环体支配者链上）→ 循环内 spawn 无克隆站点。改标准自然环（回边 n→s 的环 = {s} ∪ 不经 s 可达 n 的块）。

## 3. 关键 soundness 修复：containsAt 拒绝间接身份键

Test 种子后 k8s_77796/89164 真竞态被 siteDisjoint（M6 对象身份护栏）误抑制。根因：同一共享 Cacher 对象，读侧穿透 spill cell 到 heap Alloc（身份 34:2@2），写侧停在 Test 局部 cell 的指针加载身份（44:2@2~）——posID 不同被误判"不相交实例"。

修复：`~`（cell 指针加载间接身份）不算完全具体化，containsAt 返回 false，护栏保守不抑制。符合护栏自身文档契约（"无法具体化的值保守不抑制"）。直接 heap Alloc（无 ~）的 per-test/per-iteration 实例区分不受影响，quic 构造器根等 FP 抑制保留。

## 4. 真实项目（TP 全保留，FP 上升如实记录）

| 项目 | M8 | M9-B | 说明 |
|---|---|---|---|
| gost | 3 = 3TP+0FP | 6 = 3TP+3FP | 3 clientAddr TP 保留；新增 now/server.0/DefaultTLSConfig（Test 种子暴露测试代码跨测试/全局访问） |
| quic-go | 6 = 1TP+5FP | 7 = 1TP+6FP | transport TP 保留；新增 retryAEADv2（待逐条标注） |
| 合并 FP 率 | 55.6% | **69.2%（9/13）** | 零漏报优先下预期权衡 |

blocking 死锁内核（范围外）新增 4 报：cockroach_1055/35073、hugo_3251、moby_29733。
新增 FP 多为测试代码跨测试/全局访问对，正是审计标记需 M9-E soundness 审计的抑制机制所涉；部分（如 DefaultTLSConfig 跨测试）若测试并行可能是真竞态，待标注。

## 5. 剩余 16 例 race-class 漏报（主类）

- **C2/C3 函数值流（最大类，~11 例）**：Until→JitterUntil→BackoffUntil 参数链、doWorkPiece 参数闭包、方法值接收者、sync.Map.Range 库回调、phase.f() 字段函数值。k8s_79631/81091/81148/88331/82239/70892、serving_3148、istio_8144、cockroach_4407、k8s_13058。
- **C4 接口动态类型流**：grpc_3090、istio_8214、serving_6472（嵌入接口链）。
- **C5 同站点多激活**：k8s_82550（B4 克隆已建但配对仍被新鲜度/激活局部抑制，需进一步诊断）。
- moby_22941（loopvar + 接口 Conn 分发）。
- C9 WaitGroup 内部状态（cockroach_4407/k8s_13058 重叠）。

## 6. 下一步（M9-C，待用户确认）

函数值流分析（参数/字段/方法值绑定 + 标准库高阶回调）是最大单一缺口，且与消 quic FP 所需动态类型流追踪同源——召回与精度同向。预期覆盖 ~9 例。
仍待用户拍板：零漏报承载形式（双层输出 vs 置信度分档）、KPI 口径（建议 race-class 26/26）。
## 7. M9-C 进展（单内核双预设 + 函数值流）

**C1 双预设核心（da788c7）**：Config.Preset(precise|audit)，Issue 加 low 档 + SuppressedBy。四条启发式抑制（freshPerInstance/activationLocalSkip/siteDisjoint/bindingSiteDisjoint）在 audit 降级 low+原因保留、precise 照旧丢弃；sound 过滤两预设均丢弃。不变量 precise⊆audit 校验通过（gost precise 6 ⊆ audit 96）。内核 14/14、heldout 21/21。

**C2 函数值流（89c14da）**：resolver.funcTargets 追踪函数常量/MakeClosure/接口解包/Parameter(paramBinds)/FreeVar(freeBinds)/Phi/单存 spill cell(Alloc+UnOp) 穿透/storedCallee，环截断+深度 8；接入 Call/Defer/Go 间接调用边。

| 指标 | M9-B | M9-C2 | 说明 |
|---|---|---|---|
| race-class 检出 | 10/26 | **11/26** | +kubernetes/70892（Anonymous，doWorkPiece 参数闭包）|
| race-class FN | 61.5% | **57.7%** | |
| nonblocking 检出内核 | 12 | 13 | 唯一变化 70892 0→1 |
| gost | 6 | 6 | 真实项目零新增 FP |
| quic-go | 7 | 7 | 同上 |
| 内核/heldout | 14/14·21/21 | 14/14·21/21 | 全绿 |
| blocking 范围外报告 | 4 | 9 | +cockroach/1462×2、etcd/7902×2、syncthing/5795×1（记 FP 不门禁）|

**C2 已诊断的剩余断点（留 C3）**：Until 链变体 88331/79631/81148/81091 的 funcTargets 已能解析到方法值绑定包装器（`go Until(p.flushBackoffQCompleted,…)` 经 FreeVar→spill cell→param 链→MakeClosure），但 flush 体内访问未传播到 goroutine 站点（accesses 不增）。断点不在函数值解析，而在**方法值接收者绑定 + 绑定包装器的站点传播**——属 C3。深度上限 8→12 实验无收益（已回退）。
