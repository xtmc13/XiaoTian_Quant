# XiaoTianQuant Matching Engine

高性能 Rust 撮合引擎——价格-时间优先的订单簿匹配核心，以独立 gRPC 服务部署。

## 技术栈

- **语言**: Rust edition 2021
- **序列化**: serde + serde_json；gRPC 路径用 prost + tonic
- **构建**: rlib 内核库 + 独立二进制 `matching-server`（gRPC 服务）
- **优化**: LTO + strip，release profile 优化

## 接入形态

撮合内核编译为 `xt_matching` rlib，由独立二进制 `matching-server` 以 tonic 暴露
`matching.v1.MatchingEngine` gRPC 服务；Go 网关经 gRPC 远程调用，一个进程按 symbol
承载多个订单簿。契约见 `proto/matching/v1/matching.proto`，Go 侧远程实现见
`gateway/internal/adapter/remote_engine.go`。

## 架构

```
┌─────────────────────────────────────────────┐
│               Go Gateway                     │
│  ┌──────────────────────────────────────┐  │
│  │  RemoteEngine (remote_engine.go)     │  │
│  │  submit / cancel / snapshot / trades │  │
│  └──────────────┬───────────────────────┘  │
└─────────────────┼───────────────────────────┘
                  │  gRPC (matching.v1)
┌─────────────────▼───────────────────────────┐
│           Rust matching-server               │
│                                              │
│  ┌──────────┐  ┌───────────┐                │
│  │ OrderBook │→│ Matching  │                │
│  │ (BTreeMap)│  │  Engine   │                │
│  └──────────┘  └───────────┘                │
│                                              │
│  - 价格-时间优先撮合                          │
│  - O(1) 订单 ID 查找 (HashMap 索引)          │
│  - 完整状态机 (New → Filled / Cancelled)     │
│  - 精度: 8 位小数 (OrderedFloat)             │
└─────────────────────────────────────────────┘
```

## 核心类型

| 类型 | 文件 | 说明 |
|------|------|------|
| `OrderBook` | `orderbook.rs` | 双向订单簿，BTreeMap 按价格排序，HashMap 按 ID 索引 |
| `MatchingEngine` | `matching.rs` | 撮合引擎，Limit/Market 订单，状态机 |
| `SignalExecutor` | `executor/` | 信号执行 / TP-SL / 持仓记录内核库 |

## 构建

```bash
# Debug
cargo build

# Release (LTO + strip, 用于生产)
cargo build --release

# 独立 gRPC 服务二进制
cargo build --bin matching-server

# 基准测试
cargo bench
```

输出产物:

- `target/<triple>/release/matching-server` —— 独立 gRPC 撮合服务

### gRPC 服务运行

```bash
# 监听地址（默认 0.0.0.0:50051）
MATCHING_BIND=0.0.0.0:50051 ./matching-server
```

服务端流 `SubscribeFillEvents` 推送 maker/taker 累计成交与 VWAP；状态/方向字符串口径：

- `side`: `buy` | `sell`
- `order_type`: `limit` | `market`
- `status`: `NEW` | `PARTIALLY_FILLED` | `FILLED` | `CANCELLED` | `REJECTED`

### 容器化 / compose 接入

- 镜像构建：`docker build -f engine/Dockerfile -t xiaotian-quant/matching:latest .`（构建上下文为仓库根，以便访问 `proto/`）。
- `docker-compose.yml` 已内置 `matching` 服务（内网 50051，健康探测 `nc -z`）；网关通过 `MATCHING_ENDPOINT=matching:50051` 接入。
- 网关侧未配置 `MATCHING_ENDPOINT` 时自动回退本地纯 Go 引擎；远程不可用时同样回退，避免撮合进程短暂不可用拖垮网关。

## 性能

基准测试目标: > 10,000 TPS (单 symbol, 单线程)

## 已知限制

- 仅支持单 symbol 引擎实例 (全局 registry 但并发锁粒度粗)
- 不支持 IOC/FOK/GTC 等 Time-In-Force 修饰符
- 不支持 Post-Only / Reduce-Only 订单修饰
- 内存引擎，重启后数据丢失
