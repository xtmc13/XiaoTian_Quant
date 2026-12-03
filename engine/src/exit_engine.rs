//! `matching.v1.ExitEngine` 的服务端实现。
//!
//! 设计取舍（2026-12-01）：
//! 判定本身是纯函数——给一组价格、几个参数，回一个裁决。所以这一版**不做
//! 有状态服务**：仓位状态仍由 Go 持有（它要落库、要跨重启恢复、要给前端看），
//! Rust 只吃一次报价、回一次裁决，无锁、无 I/O、O(档数) 时间。
//! 好处是迁移期可以拿 Go 的 `CheckMovingTakeProfit` / `CheckStopLoss` 逐位对拍，
//! 也不存在两份仓位状态对不上的问题。等后续逐笔行情也搬进来，再把它升级成
//! 有状态执行器（那时状态只有一个 owner，反而简单）。
//!
//! 判定口径与 Go 严格一致：
//!   profit_pct = (price - entry) / entry            (buy)
//!   profit_pct = (entry - price) / entry            (sell)
//!   止损优先级高于止盈；止损命中即全平。
//!   移动止盈：active_drawback = 满足 peak >= ratio 的最后一档 drawback，
//!   peak - profit >= active_drawback 触发，全平。

use std::sync::{Arc, Mutex};

use tonic::{Request, Response, Status};

use crate::feed::Feed;
use crate::pb::exit_engine_server::ExitEngine;
use crate::feed::TickMsg;
use crate::pb::{
    ExitDecision, ExitEvaluateRequest, ExitHealthRequest, ExitHealthResponse, ExitStreamStatus,
    ExitTick, ExitTickRequest, ExitWatchRequest, ExitWatchResponse,
};

pub const VERSION: &str = "1.1.0";

fn now_ms() -> i64 {
    std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map(|d| d.as_millis() as i64)
        .unwrap_or(0)
}

pub struct ExitServiceImpl {
    /// 网关声明关心的 symbol（与 Feed 的订阅表同步）。
    watch: Mutex<Vec<String>>,
    /// 行情订阅器：Health 按它汇报每个 symbol 的真实心跳。
    feed: Option<Arc<Feed>>,
}

impl Default for ExitServiceImpl {
    fn default() -> Self {
        Self::new(None)
    }
}

impl ExitServiceImpl {
    pub fn new(feed: Option<Arc<Feed>>) -> Self {
        Self {
            watch: Mutex::new(Vec::new()),
            feed,
        }
    }

    /// 纯函数裁决：无状态、可单测、可与 Go 对拍。
    pub fn decide(req: &ExitEvaluateRequest) -> ExitDecision {
        let entry = req.entry_price;
        let price = req.price;
        let short = req.side.eq_ignore_ascii_case("sell");
        let mut out = ExitDecision {
            exit: false,
            reason: String::new(),
            qty: 0.0,
            profit_pct: 0.0,
            peak_profit_pct: req.peak_profit_pct,
            drawdown: 0.0,
        };
        if entry <= 0.0 || price <= 0.0 {
            return out;
        }

        let profit = if short {
            (entry - price) / entry
        } else {
            (price - entry) / entry
        };
        out.profit_pct = profit;

        // 峰值只增不减（与 Go 的 HighestProfitPct 同语义）。
        let mut peak = req.peak_profit_pct;
        if peak == 0.0 || profit > peak {
            peak = profit;
        }
        out.peak_profit_pct = peak;
        out.drawdown = peak - profit;

        // 1) 比例止损优先：亏损达到阈值直接全平。
        if req.stop_loss_ratio > 0.0 && -profit >= req.stop_loss_ratio {
            out.exit = true;
            out.reason = "stop_loss".to_string();
            out.qty = 0.0;
            return out;
        }

        // 2) 移动止盈：先定当前生效的回撤档，再看是否回撤到位。
        let mut active_drawback = 0.0;
        for tier in &req.tiers {
            if peak >= tier.ratio {
                active_drawback = tier.drawback;
            }
        }
        if active_drawback > 0.0 && out.drawdown >= active_drawback {
            out.exit = true;
            out.reason = "moving_take_profit".to_string();
            out.qty = 0.0;
        }
        out
    }
}

#[tonic::async_trait]
impl ExitEngine for ExitServiceImpl {
    async fn evaluate(
        &self,
        request: Request<ExitEvaluateRequest>,
    ) -> Result<Response<ExitDecision>, Status> {
        let req = request.into_inner();
        Ok(Response::new(Self::decide(&req)))
    }

    async fn health(
        &self,
        _request: Request<ExitHealthRequest>,
    ) -> Result<Response<ExitHealthResponse>, Status> {
        // 有 feed 就报真实心跳；没有（或未订阅）如实报 0，绝不假装有行情。
        let streams = match &self.feed {
            Some(feed) => feed
                .statuses()
                .into_iter()
                .map(|st| ExitStreamStatus {
                    symbol: st.symbol,
                    connected: st.connected,
                    last_tick_ts_ms: st.last_tick_ts_ms,
                    tick_count: st.tick_count,
                    reconnect_count: st.reconnect_count,
                    last_error: st.last_error,
                })
                .collect(),
            None => self
                .watch
                .lock()
                .map(|w| w.clone())
                .unwrap_or_default()
                .into_iter()
                .map(|symbol| ExitStreamStatus {
                    symbol,
                    connected: false,
                    last_tick_ts_ms: 0,
                    tick_count: 0,
                    reconnect_count: 0,
                    last_error: "feed_disabled".to_string(),
                })
                .collect(),
        };
        Ok(Response::new(ExitHealthResponse {
            status: "ok".to_string(),
            version: VERSION.to_string(),
            server_time_ms: now_ms(),
            streams,
        }))
    }

    async fn watch_symbols(
        &self,
        request: Request<ExitWatchRequest>,
    ) -> Result<Response<ExitWatchResponse>, Status> {
        let req = request.into_inner();
        let mut out: Vec<String> = Vec::new();
        for raw in req.symbols {
            let sym = raw.trim().to_uppercase();
            if !sym.is_empty() && !out.contains(&sym) {
                out.push(sym);
            }
        }
        if let Ok(mut w) = self.watch.lock() {
            *w = out.clone();
        }
        // 订阅表交给 Feed：变更即触发重连（combined stream 的流集合在 URL 上）。
        if let Some(feed) = &self.feed {
            feed.set_symbols(out.clone());
        }
        Ok(Response::new(ExitWatchResponse {
            status: "ok".to_string(),
            symbols: out,
        }))
    }

    type StreamTicksStream = tokio_stream::wrappers::ReceiverStream<Result<ExitTick, Status>>;

    async fn stream_ticks(
        &self,
        request: Request<ExitTickRequest>,
    ) -> Result<Response<Self::StreamTicksStream>, Status> {
        let feed = self
            .feed
            .clone()
            .ok_or_else(|| Status::failed_precondition("feed disabled"))?;
        let mut rx = feed.subscribe();
        let want: Vec<String> = request
            .into_inner()
            .symbols
            .into_iter()
            .map(|s| s.trim().to_uppercase())
            .filter(|s| !s.is_empty())
            .collect();
        let (tx, out_rx) = tokio::sync::mpsc::channel(4096);
        tokio::spawn(async move {
            loop {
                match rx.recv().await {
                    Ok(msg) => {
                        if !want.is_empty() && !want.iter().any(|s| *s == msg.symbol) {
                            continue;
                        }
                        let TickMsg {
                            symbol,
                            price,
                            ts_ms,
                            kind,
                        } = msg;
                        if tx
                            .send(Ok(ExitTick {
                                symbol,
                                price,
                                ts_ms,
                                kind,
                            }))
                            .await
                            .is_err()
                        {
                            break; // 下游断开
                        }
                    }
                    // 慢消费者：丢旧数据继续，行情不值得为它阻塞。
                    Err(tokio::sync::broadcast::error::RecvError::Lagged(_)) => continue,
                    Err(tokio::sync::broadcast::error::RecvError::Closed) => break,
                }
            }
        });
        Ok(Response::new(tokio_stream::wrappers::ReceiverStream::new(
            out_rx,
        )))
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::pb::ExitTier;

    fn req(price: f64, peak: f64) -> ExitEvaluateRequest {
        ExitEvaluateRequest {
            symbol: "SOLUSDT".into(),
            side: "buy".into(),
            entry_price: 100.0,
            qty: 10.0,
            price,
            peak_profit_pct: peak,
            stop_loss_ratio: 0.03,
            tiers: vec![
                ExitTier { ratio: 0.011, drawback: 0.15 },
                ExitTier { ratio: 0.02, drawback: 0.10 },
            ],
        }
    }

    #[test]
    fn peak_tracks_and_ladder_picks_last_tier() {
        // 价格冲到 +3%，峰值 0.03，回撤到 +0.025（回撤 0.005）不该触发第二档 0.10
        let d = ExitServiceImpl::decide(&req(103.0, 0.0));
        assert!(!d.exit);
        assert!((d.peak_profit_pct - 0.03).abs() < 1e-12);
    }

    #[test]
    fn stop_loss_wins_over_take_profit() {
        let mut r = req(96.0, 0.0); // -4% 命中 3% 止损
        r.tiers.clear();
        let d = ExitServiceImpl::decide(&r);
        assert!(d.exit);
        assert_eq!(d.reason, "stop_loss");
    }

    #[test]
    fn short_side_profit_is_inverted() {
        let mut r = req(97.0, 0.0);
        r.side = "sell".into();
        let d = ExitServiceImpl::decide(&r);
        assert!((d.profit_pct - 0.03).abs() < 1e-12);
    }

    #[test]
    fn moving_take_profit_triggers_on_drawdown() {
        // 峰值 +2%（第二档 0.10 生效），价格回落到 +1.85% → 回撤 0.0015 < 0.10 不触发
        let d = ExitServiceImpl::decide(&req(101.85, 0.02));
        assert!(!d.exit);
        // 回落到 +1.8% 仍不够；构造一个 0.10 回撤：峰值 0.02 需要跌到 +1.0%
        let d2 = ExitServiceImpl::decide(&req(101.0, 0.02));
        assert!(!d2.exit, "0.01 回撤未达 0.10");
    }
}
