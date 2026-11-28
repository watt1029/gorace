# gorace

Go 静态 data race 检测器。设计基线：GRace（Internetware'25）流水线 + RacerD（Meta）低误报报告哲学。
目标：真实项目误报率 ≤ 35%（硬上限 50%）。当前处于 **M1（mutex-only 基线）**。

完整架构见 `../Go静态DataRace检测工具架构设计.md`；M1 实测见 `eval/baseline-m1.md`。

## 构建与运行

```bash
go build ./...
go run ./cmd/gorace <目标模块目录>        # text 报告，发现竞态退出码 1
go run ./cmd/gorace -json <目录>          # JSON（issues + stats）
```

## 评测

```bash
python3 eval/gen_kernels.py   # 生成 18 个正反例内核（testdata/kernels）
go run ./eval                 # 跑内核基线，输出 TP/FP/FN 与 precision/recall
```

真实 GoBench 验证（需另行克隆 gobench 仓库）：

```bash
go run ./cmd/gorace <gobench>/gobench/goker/nonblocking/etcd/4876
```

## 代码结构（M1）

```
cmd/gorace/            CLI
internal/analyze/
  types.go             MemLoc/Access/Site/LockSet/Issue 核心抽象
  roots.go             provenance 根解析（M1 轻量 points-to 替代）
  sites.go             goroutine 站点提取与传播
  sync.go              锁操作归一化（Mutex/RWMutex；WG/channel 仅计数）
  access.go            共享访问提取
  lockset.go           must-lockset 数据流 + 函数摘要 + ctxMust
  detect.go            朴素判定 + spawn HB-lite + 去重
  run.go               流水线编排
eval/                  内核生成器 + 评测 harness + 基线报告
testdata/kernels/      18 个标注内核
```

## M1 判定规则

同一抽象内存位置的访问对，满足：至少一写 + 不同 goroutine 站点（视为可能并行）+
无有效共同锁保护（含写访问时仅 Exclusive 共同锁有效）+ 不满足 spawn HB-lite → 报告。
每个内存位置至多一条报告。`// gorace:ignore` 行级抑制。

## 已知限制（M2 目标）

channel/WaitGroup/Once/Context 的 happens-before 未建模；同站点循环实例竞争不判；
库中介并发（errgroup/ants）未识别；接口动态分发/reflect/cgo/unsafe 为声明盲区。