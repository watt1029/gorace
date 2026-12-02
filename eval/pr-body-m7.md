# M7：R6-e 绑定站点限制护栏（消 quic 构造器根 FP）

## 背景

M6 后 quic-go 仍 7FP（合并 FP 率 63.6%），KPI <50% 未达。剩余 FP 主因是 ginkgo 各测试各自 new 对象、共用库函数在不同测试站点被调造成的跨激活假共享。本 PR 落地 R6-e。

## 改动

**R6-e**（`internal/analyze/site_resolve.go` + `detect.go`）：`rootBindingSites(rt, f)` 计算根对象 rt 能到达函数 f 的存活站点上界——f 的 spawn 入口站点 + 把 rt 绑定到 f 形参的调用方站点 + rt 在 f 内创建/捕获时的 f 自身站点。`bindingSiteDisjoint` 把配对访问站点限制到各自存活集合后无并行站点对则抑制。仅对 Alloc 根生效，覆盖同步绑定/spawn/创建捕获全部途径，sound。

## 结果

| 指标 | M6 | M7 |
|---|---|---|
| 内核 / heldout | 14/14、21/21 | **14/14、21/21（保持）** |
| GoKer | 7 报 0 FP | **7 报 0 FP（保持）** |
| gost | 3 TP | **3 TP（保持）** |
| quic-go | 8 = 1TP+7FP | **6 = 1TP+5FP** |
| 真实项目合并 FP 率 | 63.6% | **55.6%（↓8pp，仍未达 <50%）** |

R6-e 消 quic self_suite / roundtrip 2 条构造器根 FP。受控集全绿，transport / cockroach#35501 真竞态保留。

## 诚实缺口（M8）

剩余 5 条 quic FP 的攻坚路径本轮已系统验证，均依赖 gorace 缺失的基础设施：
- **调用图完备性**：跨二进制 R6-g 站点 BFS 仅标记 6/357 站点（spawn 在多实现接口/闭包/方法值后不可达）。
- **上下文敏感对象身份**：conn_id_generator/frame_sorter 构造器根需站点标签身份解析（resolveParamAt 经 ginkgo/多站点 helper 空链）。
- **循环体局部量捕获新鲜度**：err 每迭代捕获 FP。
- **方法值接收者绑定**：send_stream 锁键 FP。

已验证死路（ginkgo 体并发 spawn 爆 FP、创建者站点限制不 sound、创建者实例区分无效、跨二进制 BFS 不完备）均回退，证据见 `eval/baseline-m7.md` §6。不为凑 KPI 引入不 sound 抑制。

## 测试

`go vet ./...` 通过；内核/heldout/GoKer/gost/quic 全量回归见基线报告 §8。