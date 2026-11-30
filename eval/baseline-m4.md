# gorace M4 基线报告（每调用新鲜度 + 激活内局部对象）

> 里程碑：M4。基线日期 2026-11-30。
> 对应设计文档：§5 P5（判定与精度）、§10（误报率预算）。
> 前置：M2（`765292c`）、M3（`61c53ae`）均已合入 master。

## 1. 结论

| 指标 | M3 | M4 | 变化 |
|---|---|---|---|
| 内核集 | 25 例，TP=11 FP=0 FN=0 | **28 例，TP=12 FP=0 FN=0** | +3 内核，precision/recall 100% |
| GoKer（103 例全量） | 10 例有报告 | 9 例有报告 | 仅 serving#3068 1→0（去除的是一条 FP，见 §4） |
| gost（28.6K LOC） | 14 条 | **3 条** | −79%，**逐条核对后 3/3 为真竞态，FP 率 0%** |

M4 的核心发现：**M3 在 gost 上残留的 14 条里，11 条属于同一类结构性误报——"同一次调用里的写→读"被站点模型当成"两次并行调用"。** 它们不是锁/HB 建模缺失，而是两个更靠底层的问题：

1. **站点是"可能集合"，不是"执行实例"**：同一个函数在多处被调用/被 spawn 时，`funcSites` 是这些站点的并集；于是一个"局部变量的写"和"紧随其后的读"各自被归到并集里的不同元素，`distinctSites` 就判成"可并行"。
2. **闭包直调缺少 HB 边**：`t.n = i; set(); go func(){ use(t.n) }()` 里 `set` 是闭包直调，M3 的调用边只认 `StaticCallee`，`call *ssa.MakeClosure` 一律放弃，丢掉了"写 → 调用 → spawn"的程序序。

修完这两点，gost 从 14 降到 3，且剩下的 3 条全部经人工核对为真竞态（`var clientAddr` 被两个子协程 check-then-use）。

## 2. M4-A：闭包直调边 + 每调用新鲜度

### 2.1 闭包直调的 HB 边（hb.go）

`callCallee()` 优先 `StaticCallee()`，否则走 `closureEntry()`：从 `MakeClosure` 取出绑定函数，并能穿透 NaiveForm 为逃逸闭包生成的 `*ssa.UnOp(MUL)` spill 槽（要求该 `Alloc` 只有一个 Store，避免把共用槽误当唯一绑定）。

同时补两处此前遗漏的图构造：

- **order 表覆盖全部 `funcSites` 函数**：M3 只给"有访问/事件"的函数建指令序号表，于是"只做 spawn 的空壳函数"不在表内，`instrBefore` 恒 false，spawn 边实际失效。改为覆盖所有 `funcSites` 的函数（`firstInstr` 判空）。
- **`collectCallSites` 遍历全部 `funcSites`**：M3 只遍历有访问的函数，漏掉"只调用闭包、自身无访问"的中转函数，导致"写 → 调用"这条边建不出来。

### 2.2 spawn 之内的两条新边（hb.go §3b）

对每个子站 `s` 与父站 `p`：

- **入口传递边** `entryKey(p) → entryKey(s.ID)`：父实例的入口必先于其体内任何 spawn。循环内 spawn 也成立，且不引入跨迭代假偏序（只连入口，不连迭代体）。
- **spawn 前完成的调用边**：遍历 `byCallee`，要求被调方在该父站点只有 1 个调用点（`perSite[p]==1`）且 `instrBefore(callIn, spawnInstr)`，把被调方在该站点的全部事件节点连到 `entryKey(s.ID)`。这覆盖"先在同步调用里做写，再 spawn 子协程读"的常见安全模式。

### 2.3 每调用新鲜度（新文件 `internal/analyze/fresh.go`）

一对访问 `a@sa`、`b@sb` 若满足以下全部条件，则必然指向两个不同分配，可丢弃：

1. `sa`、`sb` 是同一条 `go` 语句的两个不同执行实例（同一 spawn 指令，或克隆站点与原站点互为基）；
2. 根 `r` 由 `*ssa.Alloc` 分配，且分配点在"单实例动态范围"内——情形 L：分配与 spawn 同函数且在同一自然循环体内；情形 F：分配所在函数的**全部运行站点**都由该 spawn 指令创建；
3. 地址未逃出实例（`escapesInstance`：未 send 到 channel、未 `MapUpdate`、未 Store 到族外内存）。

效果：gost `ssh.go` 的 `ln`（649 写 ↔ 661 读）与 `t.1`（667 写 ↔ 692 读）消失——`tcpipForwardRequest` 在 `for req := range reqs` 里被 spawn，`t`/`ln` 是每次调用独立的局部量。

**健全性护栏（两道回归 bug）**：

- `inNaturalLoop` 最初把"任一前驱块的后继是循环头"都当成回边源点，`entry → h` 这条前向边被误判，循环外的分配点被算成循环体内，导致内核 16（loop-intra-site）1→0。改为先枚举真回边源点（后继是 `h` 且被 `h` 支配），再从源点沿前驱反搜并要求 `dominates(h, p)`。
- 内核 26（闭包直调写 → spawn 后读）修复后仍报 1，排查出上述 order 表 / `collectCallSites` / 入口传递边三层缺失叠加（前两层让边根本不生成）。三层补齐后 26 → 0、27 → 0、28 保持 1。

## 3. M4-B：激活内局部对象（activation-local）

### 3.1 规则

若根 `r` 由函数 `F` 中的 `*ssa.Alloc` 分配且地址未逃出该次调用，则 `r` 的生命周期落在 **`F` 的一次激活**之内，只可能被 `F` 本身、`F` 的同步被调、或 `F` 内部 spawn 的子协程访问。于是：

- 两个访问若都不来自"`F` 内部 spawn 的子协程"，则它们都在该次激活的本线程上，**必然由程序顺序串行**；
- 若两个访问分别被归到 `F` 的两次不同激活（原始站点 vs 克隆站点），它们本就是两个不同对象。

判据：`insideActivation(s, F)` = 站点 `s` 的 spawn 指令所在函数属于 `F` 的**同步调用子树**（只经普通调用，不含 `go`/`defer`，`callTree` 惰性计算 + 记忆化）。任一方 `insideActivation` 为真则保留，交给 HB/锁继续判。

**这一条正是 gost 剩余 11 条误报的统一成因**：`node := nodes[0]`（`chain.getConn`）、`&udpServerConnConfig{...}`（`listenLoop`）、`for _, p := range *ps`（`Permissions.Can`）都是每激活独立的局部量，却被跨激活配对。

### 3.2 保留与否的边界

- **保留**：`var clientAddr` 那类"函数内声明、被函数内 spawn 的两个子协程共享"的局部量——两个访问站点都是 `F` 内部 spawn，`insideActivation` 为真，照常判定并报出（gost 的 3 条 TP 正是此形态）。
- **保留**：`spawn` 之后再写局部量（内核 28），子协程站点在 `F` 内。
- **放弃**（文档化盲区）：`defer`、runtime 回调、以及对象经同步调用被塞进全局容器（`escapesInstance` 看不见的间接逃逸）不在本规则覆盖内。

### 3.3 试过但无收益的改动

把 `access.go` 里"root.Sites 与 funcSites[fn] 交集为空则回退全站点"改成直接跳过该根（更严格的对象归属）：内核与 gost 均无变化（这些根的归属集合本来就包含两个站点），已回退，避免引入无收益的行为变更与漏报风险。

## 4. gost 14 → 3 逐条标注

| # | 报告 | 位置（A ↔ B） | M4 判定 | 依据 |
|---|---|---|---|---|
| 1 | `clientAddr` | ss.go:351 ↔ 387 | **TP** | `var clientAddr` 局部量，两个子协程无同步 check-then-write vs 读 |
| 2 | `clientAddr` | socks.go:1251 ↔ 1287 | **TP** | 同上 |
| 3 | `clientAddr` | socks.go:1340 ↔ 1368 | **TP** | 同上 |
| 4 | `ln` | ssh.go:649 ↔ 661 | FP（M4-A 消） | 循环内 spawn 的每调用局部量，两个克隆实例是两次不同调用 |
| 5 | `t.1` | ssh.go:667 ↔ 692 | FP（M4-A 消） | 同上 |
| 6 | `node` | chain.go:284 ↔ 286 | FP（M4-B 消） | 同一激活内 `node := nodes[0]` 后紧接 `node.Client.Dial` |
| 7 | `node` | chain.go:301 ↔ 303 | FP（M4-B 消） | `for _, node := range nodes[1:]` 每次迭代的局部 copy |
| 8 | `node.8` | socks.go:1893 ↔ node.go:155 | FP（M4-B 消） | `node := chain.LastNode()` 后同步调用 `GetBool` 读同一 copy |
| 9 | `lastNode.8` | forward.go:453 ↔ node.go:155 | FP（M4-B 消） | 同上 |
| 10 | `complit.1` | udp.go:108 ↔ 220 | FP（M4-B 消） | `&udpServerConnConfig{...}` 在 `listenLoop` 内构造，同步传给 `newUDPServerConn` 读 |
| 11 | `complit.1` | ftcp.go:105 ↔ 220 | FP（M4-B 消） | 同上（另一处 `listenLoop`） |
| 12 | `complit.1` | forward.go:692 ↔ 220 | FP（M4-B 消） | 同上 |
| 13 | `p.0` | permissions.go:181 ↔ 123 | FP（M4-B 消） | `for _, p := range *ps` 的循环变量 copy vs 只读配置的二次 range |
| 14 | `portRange.0` | permissions.go:96 ↔ 64 | FP（M4-B 消） | 同上（`PortSet.Contains`） |

**实测 FP 率 = 0/3 = 0%**（M3 为 2/14 ≈ 14%，且当时 12 条未标注）。

统计口径提醒：gost 剩余报告只有 3 条，样本极小；按 rule of three，0/3 的 95% 置信上界约 63%，因此这份 0% 只能作为"抽样无 FP"的证据，不能当作全局 FP 率的下游承诺。真正的置信度要等 M5 扩到多仓库（≥30 条标注样本）。

## 5. 内核基线（28 例，全对）

M2/M3 的 25 例全部保持。新增：

| 内核 | 期望 | 实报 | 结论 | 验证点 |
|---|---|---|---|---|
| 26-closure-call-order | 0 | 0 | TN | 闭包直调写 → 之后 spawn 的子协程读；M3 报 1，M4 补全调用/入口传递边后判无竞态 |
| 27-loop-local-fresh | 0 | 0 | TN | 循环内 spawn 的被调函数局部对象每调用独立，跨实例配对是结构性误报 |
| 28-local-write-after-spawn | 1 | 1 | TP | spawn 之后再写每调用局部对象：新鲜度/激活规则不得吞掉同实例内 parent↔child 真竞态 |

precision = 100.0%，recall = 100.0%（n=12 TP，无 known 豁免）。

## 6. GoKer 全量回归（103 例）

用 `eval/goker_regress.sh` 跑 M4 与 M3 两个二进制逐例对比，**仅一处差异**：

- `nonblocking/serving/3068`：1 → 0。

逐条核对该例被去掉的报告：A = `serving3068_test.go:33`（`work()`，读 `work`）、B = `serving3068_test.go:30`（`for work := range i.workCh`，写 `work`），两个站点都是同一条 `go func(){...}`（29 行）的 worker 实例。`work` 是 worker 闭包体内每次调用独立的 range 变量，两个 worker 各有自己的 `work`，配对本身就是误报（激活内局部对象）。

该内核的真实缺陷是 `close(i.workCh)` 与其他 goroutine `i.workCh <- w` 竞争引发的 **send on closed channel panic**，不属于 data race 范畴，本工具不建模。因此本例"1→0"是去掉一条误报，不是漏报；但它使"有报告的内核数"从 10 降到 9，指标口径上需如实记录。

其余 102 例完全一致：cockroach#35073/6181/35501、hugo#3251、etcd#4876/8194、grpc#1748、istio#16742、kubernetes#77796/89164 保持检出。

## 7. 已知限制（M4）

- **激活规则依赖"地址不逃出该次调用"**：对象经同步调用被写入全局/共享容器时 `escapesInstance` 看不见，仍可能漏报（保守方向）。
- **同步调用子树是语法近似的**：经接口/函数值间接调用的"同步被调"不在 `callTree` 里，其 spawn 会被当成"激活外"，可能多丢候选（漏报方向）。
- 每调用新鲜度只认"同一条 spawn 指令的两个实例"，跨两条不同 spawn 指令的"同源多次调用"仍保守配对。
- 字段投影仅值结构体/数组；指针/slice/map 根的整体访问不做投影重叠。
- channel 只建唯一 `send→recv`；select 多路、多 sender 未细化（etcd#3077/#9446 漏报）。
- `sync.Pool`、`time.AfterFunc`、`t.Parallel()` 未建模。

## 8. 下一步（M5 候选）

1. 多仓库扩样（≥3 个 10K+ LOC 仓库、≥30 条人工标注），把 FP 率从"抽样 0/3"变成可信区间。
2. 多方 channel 偏序（select / 多 sender / buffered 队列）。
3. 间接调用的同步子树建模（函数值 / 接口方法集），补齐激活规则的漏报侧。
4. SARIF 输出 + 稳定报告 ID（`Pos` 已稳定，`site id` 跨运行不稳定）+ CI 集成。

## 9. 复现

```bash
go run ./eval testdata/kernels                       # 28 例，100%/100%
bash eval/goker_regress.sh <bin> <gobench-root> out  # GoKer 全量
./gorace <repo>                                       # 真实仓库（gost: 3 issue）
```

Go 1.23 / golang.org/x/tools v0.28.0；内核 19–21 需 golang.org/x/sync v0.10.0。
