# gorace M8 基线报告（调用图完备性基础设施 + 精确根因诊断）

> 里程碑：M8（部分）。基线日期 2026-12-02。
> 分支：`feat/m8-callgraph-identity`（基 `3037f74` = M7）。
> 输入：架构设计附录B 差距清单，用户批准"合入附录 + 进行 M8 开发"。主攻调用图完备性 + 上下文敏感对象身份以达 KPI。

## 1. 结论

| 指标 | M7 | M8 | 变化 |
|---|---|---|---|
| 内核集（14 例） | TP=14 FP=0 FN=0 | **TP=14 FP=0 FN=0** | 保持 100% |
| heldout（35 例） | TP=21 FP=0 FN=0 | **TP=21 FP=0 FN=0** | 保持 100% |
| GoKer（103 例） | 7 报 0FP | **7 报 0FP** | strict 6/20、race-class 7/26 不变 |
| gost | 3TP | **3TP** | 保持 FP 率 0% |
| quic-go | 6 = 1TP+5FP | **6 = 1TP+5FP** | 不变 |
| **真实项目合并 FP 率** | **55.6%** | **55.6%** | **KPI <50% 仍未达标** |

**一句话**：M8 落地了调用图完备性的**基础设施**（多实现去虚化 may 集 + 精度流水线单目标隔离 + 接收者类型驱动 narrowing），全部 sound、受控集全绿，但**对目标 5 条 quic FP 精度中性，KPI 未推进**。本轮把 5 条 FP 的消除机制逐一精确定位到具体代码缺口，并实测验证了多条攻坚路径的爆炸/不 sound 风险（见 §4），为后续 M8 完整实现划定了安全边界。**不为凑 KPI 引入不 sound 抑制。**

## 2. 本轮提交链（新→旧）

```
eae2c91 [feat] M8-B（部分）：接收者类型驱动去虚化 narrowing
16b08af [feat] M8-A：多实现去虚化基础设施（allImpls may 集）+ 精度流水线单目标隔离
3037f74 [docs] M7（基）
```

## 3. 已落地（sound、精度中性基础设施）

### M8-A：多实现去虚化 + 精度隔离（`devirt.go`/`run.go`/`roots.go` 等）

- `buildInvokeTargets` 返回多目标 may 集（`allImpls` 替代 `uniqueImpl`，收集全部目标包实现）。
- **关键架构决策**：完整 may 目标集（`invokeMulti`）只作调用图完备性基础设施；精度流水线（站点传播/对象身份/锁集/HB/新鲜度）仍用单目标解析（`invokeSingle` = len==1 子集）。
- 依据：设计文档规定多实现接口属 tainted 盲区；实测多目标 union 进精度流水线会撑爆根解析与 HB 节点（§4.1）。

### M8-B（部分）：接收者类型驱动 narrowing（`devirt.go`）

- 多实现接口调用，若接收者动态类型经 `MakeInterface` 操作数类型**语法**唯一确定（`uniqueRecvType`），narrowing 到该具体类型方法（`implForType`）。
- 逐调用点 narrowing，不做全局 may union。sound、受控集全绿。
- **局限**：对 send_stream FP 中性（§5.2）。

## 4. 本轮实测验证的风险路径（证据，避免重蹈）

### 4.1 多目标 union 进精度流水线 → OOM / HB 闸门断路（已隔离）

把多实现 may 集直接用于站点传播 + 接收者绑定：
- gost **OOM 被杀**（exit 137）：根解析 may-alias 路径组合爆炸。
- 改为仅站点传播多目标后 gost 恢复，但 **HB 节点 4010→44380 超 `maxHBNodes=30000` 闸门**，`buildHB` 第 2 段"站内跨函数调用边"整段被跳过 → "spawn 前写 → 子协程读"的 HB 链断裂 → gost 冒出 4 条 FP（ln/pc1/pconn/cc，均经源码核对为 FP）。
- 结论：多目标 may 集**不能**进精度流水线。已隔离为独立基础设施。

### 4.2 测试入口种子 → 暴露潜在 FP（已回退）

把 TestXxx/BenchmarkXxx 种子化归站点 0（补调用图从 main 经反射不可达的测试入口）：
- gost accesses 3302→5447，冒出 2 条新 FP：
  - `now`（selector.go:242↔261）：写在前、子协程读，但 spawn 经 `sort.Slice` 库中介调用链，静态调用图断链 → HB 不可证 → FP。
  - `server.0`（server.go:40↔52）：`s.Listener` 条件写（nil 守卫），测试已在字面量初始化非 nil，写路径实际不执行 → 路径不敏感 FP。
- 合并 FP 率反升到 63.6%。结论：扩测试覆盖会暴露精度流水线够不着的潜在 FP，**KPI 优先阶段不进精度流水线**。已回退。

## 5. 剩余 5 条 quic FP 的精确机制诊断（本轮新增证据）

### 5.1 构造器根 ×2（conn_id_generator.go:117↔122、frame_sorter.go:221↔227）

- 根对象（connection 内嵌 connIDGenerator / frameSorter）创建在多站点 ginkgo helper（BeforeEach/Describe 闭包）。
- `siteDisjoint` 要求两侧访问都解析出 `posID@创建站点` 标签才抑制；但创建函数 helper 的 `funcSites` **不覆盖** It 访问站点（ginkgo 框架经反射分别调 BeforeEach 与 It，静态调用图无 BeforeEach→It 边）→ `resolveAt(Alloc, 访问站点)` 因 `hasSite(helper, 访问站点)=false` 返回 nil → 不抑制。
- **所需机制**：ginkgo BeforeEach→It 顺序执行建模 + 每 It 独立 BeforeEach 实例标签。M7 已证并发 spawn 建模爆 95–526 FP，必须顺序 HB 链 + 实例区分，属重基础设施。

### 5.2 send_stream.go:323↔351（方法值/接口接收者锁键）

- 实测 `ctxMust[isNewlyCompleted] = ∅`：两调用方 cancelWriteImpl（must={sendStream.mutex ~.0}）与 OnAcked（**must=∅**）锁键交集空。
- OnAcked 经多实现接口 `ackhandler.FrameHandler` 分发，单实现去虚化失败 → 接收者形参未绑定 → `s.mutex.Lock()` 的 `resolve(接收者)=∅` → 锁键空。
- M8-B 语法 narrowing 无效：调用点接收者是经存储/转换流动的接口值（非直接 MakeInterface）；且 `(*sendStreamAckHandler)(s)` 转换使**动态类型 sendStreamAckHandler ≠ resolve 穿透后的对象类型 sendStream**，语法提取与现有 resolve 都拿不到正确动态类型。
- **所需机制**：MakeInterface 动态类型流追踪（沿存储/字段/形参传播接口值的动态类型），按动态类型绑定接收者 + 解析对象身份。需防 may-union 爆炸（仅唯一类型 narrowing）。

### 5.3 err（cancelation_test.go:605↔616，每迭代捕获）

- `err` 在 for 循环体内 `:=` 声明（每迭代新实例，Go1.20 亦然），被同迭代 spawn 的协程捕获写@616；读@605 在 `if err!=nil{…continue}` 分支。
- 同迭代：读分支（err!=nil→continue）与 spawn（仅 err==nil 到达）**互斥**；跨迭代：不同 err 实例。故无竞态。
- **所需机制**：循环体局部量捕获新鲜度（区分 body-local `:=` 每迭代新实例 vs range/for-init 共享 loopvar）+ 互斥分支判定。必须不误伤 cockroach_35501 等 loopvar 真竞态（soundness 红线）。

### 5.4 SupportedVersions（config.go:70↔interop/client/main.go:110，跨二进制）

- 读在 quic 库 server 路径函数（仅 server 二进制可达），写在 interop/client 的 main。
- **所需机制**：函数级二进制可达标记（从各 main 经**完整调用图**含多实现 invoke 边 BFS）。M7 站点级 BFS 仅 6/357（调用图不完备）；M8-A 已备完整 may 调用图，但函数级标记需区分"库函数被哪些二进制的 API 路径可达"，server 专属函数不应被 client 二进制标记。

## 6. KPI 数学与缺口

- 真实项目合并：TP=4（gost3+quic1），FP=5（quic）。FP 率 5/9≈**55.6%**。
- <50% 需 FP≤3（再消≥2）；≤35% 需 FP≤2（再消≥3）。
- 5 条 FP 各需独立重基础设施（§5），无一可在当前精度流水线上 sound 速消。

## 7. 后续 M8 完整实现路线（按杠杆/风险排序）

1. **MakeInterface 动态类型流追踪**（消 send_stream，1 FP）：接口值动态类型沿存储/字段/形参传播，唯一类型时绑定接收者。中等工作量，需防爆炸。
2. **循环体局部量捕获新鲜度 + 互斥分支**（消 err，1 FP）：区分 body-local vs loopvar，soundness 红线严格回归 cockroach_35501。
3. **函数级二进制可达标记**（消 SupportedVersions，1 FP）：消费 M8-A 完整调用图，从各 main BFS。
4. **ginkgo BeforeEach→It 顺序实例建模**（消构造器根 ×2，2 FP）：最重，顺序 HB + 每 It 实例标签。

完成 1+2 → FP 3/7=42.9%（达 <50% 硬线）；完成 1+2+3 → FP 2/6=33.3%（达 ≤35% 目标）。

## 8. 复现命令

```bash
export PATH=/opt/go/bin:$PATH GOFLAGS=-mod=mod GOTOOLCHAIN=local GOPROXY=https://goproxy.cn,direct
go build -o /tmp/gorace-m8 ./cmd/gorace
go run ./eval testdata/kernels        # 14/14
go run ./eval testdata/heldout        # 21/21（运行后 git checkout -- eval/baseline-m1.json）
bash eval/goker_regress.sh /tmp/gorace-m8 /tmp/gobench/gobench /tmp/goker-m8.txt   # 7 报 0FP
/tmp/gorace-m8 /tmp/gost              # 3 TP
/tmp/gorace-m8 /tmp/quic-go           # 6 = 1TP + 5FP
```