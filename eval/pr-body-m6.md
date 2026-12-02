# M6：R6 激活根扩展（同函数直接访问豁免 + 站点上下文对象身份护栏）

## 背景

M5 把受控测试集做到零误报零漏报，但真实项目误报率 KPI（<50%）在 quic-go 上未达标（11/12 FP）。缺口主因是 R6：激活根仅限 `Alloc`，`Param`/合成根上的跨激活假共享未抑制。本 PR 落地 R6 的两条 sound 子规则。

## 改动

- **R6a**（`internal/analyze/fresh.go`）：`activationLocalSkip` 增 `sameFDirect` 分支——两条访问都直接在函数 F 体内、根为 F 内 Alloc 时，各运行在独立激活、触碰各自局部实例，免逃逸豁免（逃逸别名上的访问构成别的配对，不漏真竞态）。
- **R6b**（新文件 `internal/analyze/site_resolve.go` + `detect.go` 接线）：判定阶段对象身份护栏。`resolveAt` 把值解析到 `posID@site` 身份键，形参/自由变量按相容调用点过滤绑定链，指针加载穿透 spill cell，Call 结果有限回传构造器（visiting 环截断）；`siteDisjoint` 在两侧完全具体化且**根身份**不相交时抑制。`rootIdentity` 只比根身份、忽略字段路径，避免吞掉同实例的整体/字段访问真竞态。

## 结果

| 指标 | M5 | M6 |
|---|---|---|
| 内核 / heldout | 14/14、21/21 | **14/14、21/21（保持）** |
| GoKer | 7 报 0 FP | **7 报 0 FP（保持）** |
| gost | 3 TP | **3 TP（保持）** |
| quic-go | 12 = 1TP+11FP | **8 = 1TP+7FP** |
| 真实项目合并 FP 率 | 73.3% | **63.6%（↓10pp，仍未达 <50%）** |

R6 消 quic 4 条 FP（newDestConnID / slicelit / conn_id_manager / gomock crypto_setup）。受控集全绿，transport 与 cockroach#35501 真竞态保留。

## 诚实缺口（M7）

剩余 7 条 quic FP 根因已 SSA 级定位，全部是更深的架构级缺口：
- **ginkgo 测试运行器执行建模**（4 条构造器根 FP）：It 体经反射运行器执行，静态调用图站点传播不全，`resolveAt` 空链。**最大杠杆，M7 主攻。**
- 每迭代捕获（err，1 条）、go 方法值锁键（send_stream，1 条）、站点级跨二进制隔离（SupportedVersions，1 条）。

跨二进制**函数级**归属已试无效并回退（库函数被 client/server 共享，标签恒相交）。

详见 `eval/baseline-m6.md`。

## 测试

`go vet ./...` 通过；内核/heldout/GoKer/gost/quic 全量回归见基线报告 §8 复现命令。