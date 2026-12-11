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

## 8. M9-C3a 传播修复 + 断点诊断修正（重要）

**C3a（83e972f，已提交）**：合成方法值绑定包装器 `fn.Pkg==nil` 不在 funcs，其体内"包装器→真实方法"调用边从不构建。buildSites 改工作list，addEdge 发现的 Pkg==nil 合成目标纳入边构建（stdlib 体不分析防站点爆炸）。验证：k8s_88331 `flushBackoffQCompleted` 现获站点 {1,3}（此前无站点）。GoKer 检出数与 C2 一致、内核 14/14·heldout 21/21 全绿、gost 6·quic 7 精度中性（accesses 5449→5464、hb 9544→9970）。**传播修复是正确性基础设施，单独不解锁内核。**

**诊断修正（推翻 C3 原假设）**：Until 链 race-class 漏报的真正断点**不是**方法值接收者绑定，而是更底层的 provenance 穿透缺口。逐层探针证实：
1. flush/Pop/Len 函数均已获站点（C3a 后）；
2. 但 `data.queue` 的 Len 读 / Pop 写**根本不在访问集**——`emitA` 因 `Root.Local==true` 跳过；
3. 根解析停在局部变量：`rootDesc=h`（接口接收者形参）、`p.2~.0~.0 local=true`（Test 闭包局部 p）。

根因：`p := createAndRunPriorityQueue()` 中 p 是持有**调用返回 heap 指针**的局部 Alloc，resolve 的 spill-cell 转发只认 `isFlowValue`（chan recv/map lookup/range），**call-return 不算 flow** → 不穿透到返回的 `&PriorityQueue{}` heap 对象 → 根判 Local → 字段访问整体被过滤。接口分发 `Interface.Pop()` 的接收者绑定虽存在（bindCall line 86），但实参链同样卡在此穿透缺口。

**结论**：剩余 Until 链（88331/79631/81148/81091）及 serving_3148/istio_8144 等属 **C7 返回值流 + C4 接口接收者穿透**，需给 resolve 增加 call-return provenance 追踪（返回值的 heap 根并集，类比 chanSends 的 returnSends）。这是 resolver 级增强，须谨慎 soundness（避免把每调用独立局部对象误判共享爆 FP），留 M9-C4 专项，不在 C3 草率改 Local 判定。

## 9. M9-C4 返回值流：两方案均未能安全解锁 race-class（负结果，已回退）

目标：消除 Until 链 race-class 漏报（88331/79631/81148/81091）。C3a 后函数已获站点，但字段访问因 Root.Local 被过滤；C4 尝试 call-return 穿透，试了两条路：

**方案 A：synth 每调用点转发（isCallResult spill-cell 转发到 resolve(Call)=synth 根）**
- 字段访问成功发射（88331 accesses 19→22），但读写根身份不匹配：读侧根=synth:调用点(PriorityQueue)，写侧根=complit(data 字面量) → 不同根不配对，Until 链仍 0。
- 全量回归：nonblocking +istio/8967（**Misuse channel 类，范围外，非 race-class**）、blocking +cockroach/7504（范围外）；**race-class 检出零变化（仍 11/26）**。
- 真实项目 FP 爆炸：**gost 6→8（+2）、quic 7→18（+11）**。根因：synth 根非 heap Alloc，freshPerInstance 新鲜度护栏无法证明每调用独立 → 每调用局部对象被暴露成跨实例假共享。
- 结论：+13 真实项目 FP 换 0 race-class 收益，纯噪声，**回退**。

**方案 B：returnRoots（resolve(Call)→被调函数实际返回对象根）**
- 在 buildFlow 收集 Return 操作数、resolveInner 加 Call 分支穿透到 callee 返回根。
- 结果 accesses 反而回落（88331 22→19）：Return 操作数常是局部 spill cell（`q := NewX(); return q` 的 q），resolve(cell) 落 Alloc Local 根（转发只发生在 UnOp 加载点，不在把 cell 当 Return 操作数解析时）→ 字段访问重新被过滤。
- 结论：需先把 Return 操作数经加载转发到 heap 对象，且与指针字段 points-to 对齐，**回退**。

**根本断点（精确）**：Until 链 race-class 漏报的真正解锁需要**跨指针字段间接的对象身份对齐**——读侧 `p.podBackoffQ.data.queue`（p→PriorityQueue 根）与写侧 `h.queue`（h→data 根）必须解析到同一 heap 对象。当前 resolver 用"provenance 根 + 字段路径 + ~ 间接标记"，指针字段加载不穿透到目标对象根（M6 soundness 修复又拒绝含 ~ 的间接身份键），导致同一对象经不同路径访问得到不同根。这是 **points-to / 对象身份建模**问题（M8-B 未竟 + M9-D 范畴），非 call-return 转发可增量解决；且任何放宽须保留每调用新鲜度否则 FP 爆炸（方案 A 实证）。

**建议**：把"对象身份对齐 + 返回值/指针字段 points-to"立为 M9-D 专项（与 M8-B 身份 narrowing 合并），先在小内核集验证身份对齐与新鲜度共存，再推真实项目。不在 C4 草率放宽 Local/转发判定。

## 10. M9-D 小内核验证：找到真正根因（NaiveForm 逃逸），但身份对齐仍差一步（已回退）

合并 M8-B 身份 narrowing，按用户要求先小内核验证。实现三件：① allocEscapesReturn 逃逸覆盖；② Call 具体化（镜像 site_resolve 有限回传 + 返回 cell 单存转发）；③ 指针字段 points-to 转发（fieldTargets）。

**突破：找到 Until 链簇的真正根因**
- gorace 用 `ssa.InstantiateGenerics|ssa.NaiveForm` 建 SSA（run.go:96）。**NaiveForm 不做逃逸分析**，`return &PriorityQueue{}` 的 complit Alloc **Heap=false**（探针实证：60:25/68:34/31:22 全 heap=false）。
- resolveInner Alloc  case 依 `!x.Heap` 判 Local → 构造器返回的对象被误判 Local → emitA 过滤其全部字段访问。这才是 Until 链（及多数 C7 返回值流）漏报的**底层根因**，比之前判断的"call-return 转发"更根本。
- 修复 allocEscapesReturn：经 Return 逃逸（直接或经一层加载）的分配覆盖 Local=false。生效后 88331 accesses 19→31、79631 18→28、81148 22→38、82239 22→40、serving_3148 31→43——**字段访问全面发射**。内核 14/14、heldout 21/21 全绿（**新鲜度与逃逸覆盖共存**）。

**仍差一步：根身份未对齐（零召回收益）**
- 全量 GoKer 检出与 C3 **完全一致**（nonblocking/blocking 零变化）；gost 6→7（+1FP）、quic 7→11（+4FP）。
- 断点精确：读侧 `p.podBackoffQ.data.queue` 根停在**中间局部 cell**（q cell @68:34，field .2~.0~.0），写侧 `h.queue` 根=data complit。Call 具体化对 createAndRunPriorityQueue 返回 q cell 而非彻底转发到 NewPriorityQueue 的 complit（60:25）；fieldTargets 按 complit 根键控，读侧经 q cell 路径键不一致 → 字段转发不触发 → 读写根不配对。
- 即：逃逸修复解决了"访问被过滤"，但"读写经不同路径访问同一对象须得到同一根"还需 Call 具体化彻底穿透返回链 + 字段键一致化。

**结论与下一步**：回退（无召回收益不提交，避免 +5FP 噪声）。但 NaiveForm Heap 根因是确凿突破。M9-D 续做：① Call 具体化沿返回链彻底转发到构造器 heap Alloc（穿透中间局部 cell）；② fieldTargets 键与读侧路径一致化（或读侧也具体化到 complit）；③ 小内核验证读写根对齐后再推真实项目。逃逸覆盖本身是正确性修复，待身份对齐完成后一并提交。

## 11. M9-D 收尾成功：race-class 11→16/26（FN 57.7%→38.5%）

在第 10 节诊断基础上完成最后一步对齐，三件协同 + 两处关键修正：
- **allocEscapesReturn**：NaiveForm 不做逃逸分析，经 Return 逃逸（直接/经一层加载）的分配覆盖误判 Local。
- **Call 具体化**：镜像 site_resolve 有限回传 + 返回 cell 单存转发，把 Call 结果具体化到构造器 heap Alloc。
- **指针字段 points-to**（fieldTargets）：指针字段加载穿透到存入对象根。
- **修正①单存 cell 无条件转发**：q_cell 存的是中间 UnOp 加载（非 Call），allFlowOrCall 不转发；改为单存（n==1）即转发到存入值（sound：cell 内容恰为该值），穿透中间加载/Alloc/Call 链。
- **修正②sync/channel cell 除外**：单存转发把 ch cell 转到 make(chan) synth 根会扰动 channel HB（15-chan-sync 已知 TN 误报）；isSyncOrChan(a.Type()) 的 cell 交 chanLocs/同步索引专管，不转发。

**最终回归（precise 预设）**：
| 指标 | M9-C3 | M9-D | 说明 |
|---|---|---|---|
| race-class 检出 | 11/26 | **16/26** | +49404/81091/82239/82550/serving_6472（全 Data race TP）|
| race-class FN | 57.7% | **38.5%** | |
| 内核 | 14/14 | 14/14 | precision/recall 100%（15-chan-sync TN 修复后全绿）|
| heldout | 21/21 | 21/21 | 100%/100% |
| gost | 6 | 20 | +14 FP（单存转发暴露每调用对象，新鲜度未尽抑）|
| quic-go | 7 | 16 | +9 FP |

FP 上升按用户"零漏报优先、FP 不设门禁"政策如实记录。剩余 10 例 race-class FN：cockroach/4407、grpc/3090、istio/8144、istio/8214、kubernetes/13058、79631、81148、88331、moby/22941、serving/3148（Until 链残余需更深层字段链对齐 + C4 接口动态类型 + C9 wg 内部状态）。

## 12. M9-D 收尾质量修复：报告非确定性根因与修复

收尾验证发现 M9-D 在大项目 gost 上报告数抖动（precise 多次运行 26/24/24/141/308…），而访问集稳定（sites=487 accesses=10033 shared_locs=3056 ×4 不变）、C3 二进制 gost 确定（6×3）、M9-D 小内核确定（1×3）。soundness 工具结果必须确定，合入前必修。

**定位（实证二分）**：
- 访问集稳定 → resolve/extractAccesses 确定，抖动在 detect 配对/抑制层。
- audit 预设近确定（530/531），precise 剧抖 → 抖动在启发式抑制谓词（precise 丢弃、audit 保留 low）。
- env 门控逐谓词禁用二分：禁 siteDisjoint → 173×3 确定；禁 bindingSiteDisjoint → 仍抖；**siteDisjoint 是唯一非确定性源**。
- siteDisjoint 调 distinctSites(a.Sites, b.Sites) 取首个相异站点对 sa/sb，再 resolveAt 具体化。追到 **sites.go buildSites 把 funcSites 的 map[int]bool 转 []int 时 `for s := range set` 迭代序随机** → funcSites[fn] 切片序抖动 → a.Sites 序抖动 → distinctSites 选不同 sa/sb → siteDisjoint 解析到不同站点实例 → 抑制结果抖动。M9-D 更多根/更大访问集使 gost 触发该路径，C3 较小未暴露。

**修复**：
- **sites.go（根因）**：funcSites 转切片时 sort.Ints 排序，a.Sites 序确定 → distinctSites/siteDisjoint 确定。
- **hb.go（防御）**：collectCallSites 按函数 RelString 排序、byCallee/perSite 迭代排序，HB 边入图序确定（近 maxHBNodes 上限时稳健）。
- **detect.go（兜底+清理）**：byRoot 按根 ID 排序迭代（best 选择/谓词求值序确定）；移除收尾期残留的 GORACE_DBG 调试块与 env 门控、未用 os 导入。

**修复后验证（全部确定）**：
| 项 | 结果 |
|---|---|
| gost precise ×6 | 27/27/27/27/27/27 |
| quic-go ×3 | 16/16/16 |
| 内核 | 14/14，precision/recall 100% |
| heldout | 21/21，100%/100% |
| GoKer 103 例 | 与 M9-D 逐例一致（diff=0），race-class 16/26 保持 |
| 双预设不变量 precise⊆audit（gost）| precise=27 ⊆ audit=531，missing=0 |

注：第 11 节表中 gost=20 为非确定期单次运行值；**确定后 gost precise 稳定为 27**（quic 16 不变）。FP 按政策如实记录、不设门禁。GoKer 小内核本就确定，召回 16/26 不受影响。
