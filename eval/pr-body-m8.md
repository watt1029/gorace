# M8：调用图完备性基础设施 + 精确根因诊断

## 概要

本 PR 落地 M8 的**调用图完备性基础设施**（sound、受控集全绿），并把剩余 5 条 quic-go FP 的消除机制逐一精确定位到具体代码缺口。**KPI（真实项目 FP 率 <50%）本轮未推进，仍 55.6%**——如实记录，不为凑数引入不 sound 抑制。

## 改动

### M8-A：多实现去虚化 + 精度隔离
- `buildInvokeTargets` 返回多目标 may 集（`allImpls` 替代 `uniqueImpl`）。
- 完整 may 集（`invokeMulti`）只作调用图完备性基础设施；精度流水线（站点传播/对象身份/锁集/HB/新鲜度）仍用单目标解析。
- 依据：设计文档多实现接口属 tainted 盲区；实测多目标 union 进精度流水线会 OOM / HB 节点超闸门断路（详见 baseline-m8 §4.1）。

### M8-B（部分）：接收者类型驱动 narrowing
- 多实现接口调用，接收者动态类型经 `MakeInterface` 操作数语法唯一确定时 narrowing 到该方法（`uniqueRecvType`/`implForType`）。
- 逐调用点、不做全局 union。sound。对 send_stream FP 中性（接收者经存储/转换流动，动态类型 ≠ resolve 对象类型）。

## 回归（全绿，与 M7 一致）

| 指标 | 结果 |
|---|---|
| 内核 / heldout | 14/14、21/21（P=R=100%） |
| GoKer | 7 报 0FP |
| gost | 3TP |
| quic-go | 6 = 1TP+5FP |
| 合并 FP 率 | 55.6%（KPI 未达） |

## 剩余 5 FP 的精确诊断与路线（baseline-m8 §5/§7）

1. **send_stream**：OnAcked 经多实现接口分发致接收者未绑定、锁键空、ctxMust 交集空。需 MakeInterface 动态类型流追踪。
2. **err**：循环体 `:=` 每迭代新实例 + 读/spawn 互斥分支。需循环体局部量捕获新鲜度（严守 loopvar 真竞态红线）。
3. **SupportedVersions**：跨二进制。需函数级二进制可达标记（消费本 PR 完整调用图）。
4. **构造器根 ×2**：ginkgo BeforeEach/It 实例区分。需顺序 HB + 每 It 实例标签（最重）。

完成 1+2 → 42.9%（达 <50%）；+3 → 33.3%（达 ≤35%）。

## 风险路径已实测隔离（baseline-m8 §4）

- 多目标 union 进精度流水线 → gost OOM / HB 44380 节点超 30000 闸门致调用边丢失冒 FP。已隔离。
- 测试入口种子 → 暴露库中介 HB 缺口/条件写路径不敏感潜在 FP（gost now/server.0），合并率反升 63.6%。已回退。

## 测试

```bash
go build -o /tmp/gorace-m8 ./cmd/gorace
go run ./eval testdata/kernels   # 14/14
go run ./eval testdata/heldout   # 21/21
bash eval/goker_regress.sh /tmp/gorace-m8 /tmp/gobench/gobench /tmp/goker-m8.txt  # 7 报 0FP
/tmp/gorace-m8 /tmp/gost         # 3TP
/tmp/gorace-m8 /tmp/quic-go      # 6
```

详见 `eval/baseline-m8.md`。