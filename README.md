# gorace

Go 静态 data-race 检测器。设计基线：GRace（Internetware'25）流水线 + RacerD（Meta）低误报报告哲学。
目标：**真实项目误报率 ≤ 35%（硬上限 50%）**。当前处于 **M2（happens-before + 循环展开 + 库中介 spawn）**。

完整架构见 `../Go静态DataRace检测工具架构设计.md`；M2 实测见 [`eval/baseline-m2.md`](eval/baseline-m2.md)，M1 见 [`eval/baseline-m1.md`](eval/baseline-m1.md)。

## 现状（M2）

| 数据集 | 结果 |
|---|---|
| 内核集 22 例 | precision 100% / recall 100%（无 known 豁免） |
| GoBench GoKer nonblocking（6 例） | 报 2，与 M1 一致（1 条结构性误报归零） |
| GoBench GoKer blocking（68 例） | 报 3，与 M1 一致（召回 4.4%） |
| 真实仓库 gost（28.6K LOC） | **130 → 30 条**，约 9.5s，密度 1.05 条/千行 |

## 构建与运行

```bash
go build ./...

./gorace <目标模块目录>            # text 报告，发现竞态退出码 1；默认 .
./gorace -json <目录>              # JSON（issues + stats）
```

报告形态：

```
[high] (*example.S).n: server.go:41 与 server.go:47
  A: server.go:41:2 (write, site#0, spawned@server.go:38:7)
  B: server.go:47:5 (write, site#1, spawned@server.go:38:7)
== 1 issue(s); sites=3 accesses=18 shared_locs=4 sync_events=7 hb_nodes=26 skipped_pkgs=0
```

## 评测

```bash
python3 eval/gen_kernels.py   # 生成 21 个正反例内核（testdata/kernels，19-21 需 go mod tidy）
go run ./eval testdata/kernels # 跑内核基线，输出 TP/FP/FN 与 precision/recall
```

真实 GoBench 验证（需另行克隆 gobench 仓库）：

```bash
./gorace <gobench>/gobench/goker/nonblocking/etcd/4876
```

## 判定规则（M2）

一个候选是同一共享位置的两次访问 (A, B)，需同时满足：

1. 至少一次是写；
2. 来自不同 goroutine 上下文（站点不同，含循环展开出的同站点兄弟实例）；
3. 对象可达这两个站点（对象→站点归属，避免"类型相同即共享"的假共享）；
4. 无共同锁保护：有效锁集（函数内 must ∪ 调用方 ctxMust）交集为空；
5. 不被任何 happens-before 边覆盖：站点内程序序、仅单调用点的跨函数调用边、spawn 边、`WG Done→Wait`、channel 唯一 `send→recv`、`close→recv`、`Once` 体→`Do`、`init→main`、`errgroup` 完成边——要求所有站点组合均被覆盖才排除。

## 代码结构

```
cmd/gorace/            CLI（-json / -audit，位置参数为目标目录）
internal/analyze/
  run.go               加载（packages.Load + SSA，坏包跳过）、流水线装配、统计
  sites.go             goroutine 站点提取（go 语句、库中介 spawn、循环展开 k=2）
  hb.go                happens-before 事件图（节点=(站点,指令)，边见判定规则第 5 条）
  sync.go              同步事件归一化（Send/Recv/Close/WGDone/WGWait/WGAdd/Once/Ctx）
  access.go            访问提取（读写、字段敏感 Loc、站点集合过滤）
  lockset.go           锁集（must 分析 + ctxMust 上下文传播）
  roots.go             对象根解析（Alloc/Global/Param/FreeVar/闭包绑定、varargs、非堆判定）
  root_sites.go        对象→站点归属（消除形参 union 造成的跨实例假共享）
  detect.go            候选配对 + 锁集/HB 过滤 + gorace:ignore 抑制
eval/                  评测 harness、内核生成器、m1/m2 基线报告
testdata/kernels/      22 个标注内核，各为独立 go module
```

依赖：`golang.org/x/tools` v0.28.0；内核 19–21 额外需要 `golang.org/x/sync` v0.10.0。

## 已知限制（M2）

- 循环内 spawn 前的父上下文访问仍保守配对（gost 约 5 条，M3 修）。
- 缺字段敏感性：整体写与字段读不配对，漏掉 range 变量捕获类竞态（cockroach#35501 真实 race 未检出）。
- channel 只建唯一 `send→recv`；select 多路、多 sender 的偏序未细化（etcd#3077/#9446 漏报）。
- context 取消只建粗粒度边；`sync.Pool`、`time.AfterFunc` 等间接启动未覆盖。
- `t.Parallel()` 未建立 HB，并行子测试共享状态会被报。

完整清单与归因见 `eval/baseline-m2.md` §7。

## 路线图

- M3：循环节点级展开、字段敏感性、多方 channel 偏序、SARIF 输出、gost 30 条人工标注
- M4：跨包/接口上下文敏感化、增量分析、CI 集成

## 参考

- GRace（Internetware 2025）
- RacerD: Black O'Et al., *RacerD: Compositional Static Race Detection*（OOPSLA 2018）
- Go memory model（2022 修订）：https://go.dev/ref/mem

## 许可证

内部工具，暂未指定开源协议。
