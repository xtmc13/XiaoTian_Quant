//! 币安 U 本位合约行情订阅（Rust 侧）。
//!
//! 目标：把逐笔行情的**接入**从 Go 挪到 Rust，为「Rust 判定 + Go 下单」补上
//! 数据源。本模块只负责：连 WS、按订阅表收 `@trade` 与 `@markPrice@1s`、
//! 维护每个 symbol 的心跳（last_tick_ts / tick_count / reconnect_count），
//! 断线自动重连（指数退避）。判定与下单都不在这里。
//!
//! 关键约束（2026-12-01）：
//! - **只统计真实行情**：任何异常/空价都不更新 last_tick_ts，避免"心跳健康但
//!   价格是脏的"。
//! - **订阅表变更即重连**：币安 combined stream 的流集合在 URL 上，运行期
//!   WatchSymbols 改了表就用版本号触发重连，不做半吊子的动态 SUBSCRIBE。
//! - **失败可见**：连接错误/重连次数都落进状态，供 Go 侧巡检与告警。
//!
//! 目前只喂心跳；下一步再把这些 tick 通过 gRPC 流推给 Go 或直接驱动判定。

use std::collections::HashMap;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Mutex, RwLock};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use tokio::sync::broadcast;
use tokio::time::{interval, sleep, timeout};
use tokio_stream::StreamExt;
use tokio_tungstenite::tungstenite::Message;
use futures_util::SinkExt;

const FUTURES_WS: &str = "wss://fstream.binance.com/stream?streams=";

/// 一条推给 Go 的行情（trade / mark_price）。ts_ms 用本地接收时刻。
#[derive(Debug, Clone)]
pub struct TickMsg {
    pub symbol: String,
    pub price: f64,
    pub ts_ms: i64,
    pub kind: String, // "trade" | "mark_price"
}

/// 单个 symbol 的行情心跳。
#[derive(Debug, Clone, Default)]
pub struct SymbolFeedStatus {
    pub symbol: String,
    pub connected: bool,
    pub last_tick_ts_ms: i64,
    pub tick_count: u64,
    pub reconnect_count: u64,
    pub last_error: String,
}

#[derive(Debug, Default, Clone)]
struct SymbolStat {
    last_tick_ts_ms: i64,
    tick_count: u64,
}

/// Feed 是行情订阅管理器：订阅表 + 每 symbol 心跳 + 连接状态。
pub struct Feed {
    symbols: RwLock<Vec<String>>,
    /// 订阅表版本号：变化时正在读的循环会退出重连。
    version: AtomicU64,
    stats: Mutex<HashMap<String, SymbolStat>>,
    connected: Mutex<bool>,
    reconnects: AtomicU64,
    last_error: Mutex<String>,
    /// 广播给 gRPC `StreamTicks` 的消费者（网关）。慢消费者会丢旧消息（Lagged），
    /// 行情场景下丢旧比阻塞行情线程正确。
    tx: broadcast::Sender<TickMsg>,
}

impl Default for Feed {
    fn default() -> Self {
        Self::new()
    }
}

impl Feed {
    pub fn new() -> Self {
        let (tx, _rx) = broadcast::channel(8192);
        Self {
            tx,
            symbols: RwLock::new(Vec::new()),
            version: AtomicU64::new(1),
            stats: Mutex::new(HashMap::new()),
            connected: Mutex::new(false),
            reconnects: AtomicU64::new(0),
            last_error: Mutex::new(String::new()),
        }
    }

    /// 设置订阅表（幂等）。返回最终生效的 symbol 列表（大写去重）。
    pub fn set_symbols(&self, raw: Vec<String>) -> Vec<String> {
        let mut out: Vec<String> = Vec::new();
        for s in raw {
            let sym = s.trim().to_uppercase();
            if !sym.is_empty() && !out.contains(&sym) {
                out.push(sym);
            }
        }
        let changed = {
            let cur = self.symbols.read().map(|g| g.clone()).unwrap_or_default();
            cur != out
        };
        if let Ok(mut g) = self.symbols.write() {
            *g = out.clone();
        }
        if changed {
            self.version.fetch_add(1, Ordering::SeqCst);
            if let Ok(mut stats) = self.stats.lock() {
                for sym in &out {
                    stats.entry(sym.clone()).or_default();
                }
            }
        }
        out
    }

    pub fn symbols(&self) -> Vec<String> {
        self.symbols.read().map(|g| g.clone()).unwrap_or_default()
    }

    /// 订阅行情广播（供 gRPC 流式透传给 Go）。
    pub fn subscribe(&self) -> broadcast::Receiver<TickMsg> {
        self.tx.subscribe()
    }

    /// 每 symbol 心跳快照（未收到过 tick 的 symbol 返回 0）。
    pub fn statuses(&self) -> Vec<SymbolFeedStatus> {
        let connected = self.connected.lock().map(|c| *c).unwrap_or(false);
        let reconnects = self.reconnects.load(Ordering::Relaxed);
        let last_error = self.last_error.lock().map(|e| e.clone()).unwrap_or_default();
        let stats = self.stats.lock().map(|s| s.clone()).unwrap_or_default();
        self.symbols()
            .into_iter()
            .map(|sym| {
                let st = stats.get(&sym).cloned().unwrap_or_default();
                SymbolFeedStatus {
                    symbol: sym,
                    connected,
                    last_tick_ts_ms: st.last_tick_ts_ms,
                    tick_count: st.tick_count,
                    reconnect_count: reconnects,
                    last_error: if connected {
                        String::new()
                    } else {
                        last_error.clone()
                    },
                }
            })
            .collect()
    }

    /// 记录一次真实 tick：时间戳取本地接收时刻（币安的事件时间对时钟同步更
    /// 敏感，本地接收时刻才是"我们的行情停了多久"的真实度量）。
    fn mark_tick(&self, symbol: &str) {
        let now = now_ms();
        if let Ok(mut stats) = self.stats.lock() {
            let ent = stats.entry(symbol.to_string()).or_default();
            ent.last_tick_ts_ms = now;
            ent.tick_count += 1;
        }
    }

    /// 启动订阅循环（进程内只调一次）。
    pub fn spawn(self: Arc<Self>) {
        tokio::spawn(async move {
            let mut backoff = Duration::from_secs(1);
            loop {
                let syms = self.symbols();
                if syms.is_empty() {
                    sleep(Duration::from_secs(1)).await;
                    continue;
                }
                let version = self.version.load(Ordering::SeqCst);
                let url = build_url(&syms);
                log_line(&format!("[feed] connecting {} symbols: {}", syms.len(), url));

                match timeout(Duration::from_secs(10), tokio_tungstenite::connect_async(&url)).await {
                    Ok(Ok((mut ws, _resp))) => {
                        backoff = Duration::from_secs(1);
                        if let Ok(mut c) = self.connected.lock() {
                            *c = true;
                        }
                        if let Ok(mut e) = self.last_error.lock() {
                            e.clear();
                        }
                        log_line("[feed] connected");

                        let mut guard = interval(Duration::from_secs(5));
                        loop {
                            tokio::select! {
                                _ = guard.tick() => {
                                    if self.version.load(Ordering::SeqCst) != version {
                                        log_line("[feed] subscription changed, reconnecting");
                                        break;
                                    }
                                }
                                msg = ws.next() => {
                                    match msg {
                                        Some(Ok(Message::Text(text))) => self.handle_text(text.as_str()),
                                        Some(Ok(Message::Ping(payload))) => {
                                            let _ = ws.send(Message::Pong(payload)).await;
                                        }
                                        Some(Ok(Message::Pong(_))) | Some(Ok(Message::Binary(_))) => {}
                                        Some(Ok(Message::Close(_))) => {
                                            log_line("[feed] server closed connection");
                                            break;
                                        }
                                        Some(Ok(_)) => {}
                                        Some(Err(err)) => {
                                            self.set_error(&format!("read error: {err}"));
                                            break;
                                        }
                                        None => {
                                            self.set_error("stream ended");
                                            break;
                                        }
                                    }
                                }
                            }
                        }

                        if let Ok(mut c) = self.connected.lock() {
                            *c = false;
                        }
                        self.reconnects.fetch_add(1, Ordering::Relaxed);
                    }
                    Ok(Err(err)) => {
                        self.set_error(&format!("connect failed: {err}"));
                        self.reconnects.fetch_add(1, Ordering::Relaxed);
                    }
                    Err(_) => {
                        self.set_error("connect timeout");
                        self.reconnects.fetch_add(1, Ordering::Relaxed);
                    }
                }

                // 指数退避，上限 30s：币安偶发限流时不打爆对端。
                sleep(backoff).await;
                backoff = std::cmp::min(backoff * 2, Duration::from_secs(30));
            }
        });
    }

    fn set_error(&self, msg: &str) {
        log_line(&format!("[feed] {msg}"));
        if let Ok(mut e) = self.last_error.lock() {
            *e = msg.to_string();
        }
        if let Ok(mut c) = self.connected.lock() {
            *c = false;
        }
    }

    /// 解析 combined stream 一行。只认 trade / markPrice 两类，价格必须 > 0。
    fn handle_text(&self, text: &str) {
        let v: serde_json::Value = match serde_json::from_str(text) {
            Ok(v) => v,
            Err(_) => return,
        };
        let stream = v.get("stream").and_then(|s| s.as_str()).unwrap_or("");
        let data = match v.get("data") {
            Some(d) => d,
            None => return,
        };
        let symbol = match data.get("s").and_then(|s| s.as_str()) {
            Some(s) => s.to_uppercase(),
            None => return,
        };

        let (price, kind) = if stream.ends_with("@trade") {
            (data.get("p").and_then(|p| p.as_str()), "trade")
        } else if stream.contains("@markPrice") {
            (data.get("p").and_then(|p| p.as_str()), "mark_price")
        } else {
            (None, "")
        };

        if let Some(raw) = price {
            if let Ok(p) = raw.parse::<f64>() {
                if p > 0.0 {
                    self.mark_tick(&symbol);
                    let now = now_ms();
                    // 无订阅者时 send 会失败，这里忽略即可。
                    let _ = self.tx.send(TickMsg {
                        symbol,
                        price: p,
                        ts_ms: now,
                        kind: kind.to_string(),
                    });
                }
            }
        }
    }
}

fn build_url(symbols: &[String]) -> String {
    let mut streams: Vec<String> = Vec::new();
    for sym in symbols {
        let lower = sym.to_lowercase();
        streams.push(format!("{lower}@trade"));
        streams.push(format!("{lower}@markPrice@1s"));
    }
    format!("{FUTURES_WS}{}", streams.join("/"))
}

fn now_ms() -> i64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_millis() as i64)
        .unwrap_or(0)
}

fn log_line(msg: &str) {
    println!("{msg}");
}
