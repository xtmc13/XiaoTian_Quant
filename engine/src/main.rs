//! Standalone gRPC matching service for XiaoTianQuant.
//!
//! Serves the `matching.v1.MatchingEngine` contract generated from
//! `proto/matching/v1/matching.proto`. One process hosts one independent
//! order book per symbol; the Go gateway reaches it over gRPC.
//!
//! The matching core itself lives in the `xt_matching` rlib. This binary only
//! adds the gRPC transport, a per-symbol registry and a fill-event broadcast
//! channel on top of it.

use std::collections::HashMap;
use std::sync::{Arc, Mutex, RwLock};

use tokio::sync::broadcast;
use tokio_stream::wrappers::BroadcastStream;
use tokio_stream::StreamExt;
use tonic::{Request, Response, Status};

use xt_matching::{
    BalanceLimits, FillUpdate, MatchingEngine, Order, OrderStatus, OrderType, Side, Trade,
};

// ── Generated protobuf stubs ──────────────────────────────────────────────

#[allow(clippy::all, unused_qualifications)]
pub(crate) mod pb {
    include!(concat!(env!("OUT_DIR"), "/matching.v1.rs"));
}

use pb::exit_engine_server::ExitEngineServer;
use pb::matching_engine_server::{MatchingEngine as MatchingEngineSvc, MatchingEngineServer};

mod exit_engine;
mod feed;
use exit_engine::ExitServiceImpl;
use feed::Feed;

// ── String <-> enum mapping (aligned with the FFI JSON wire format) ───────

fn parse_side(raw: &str) -> Result<Side, Status> {
    match raw.to_lowercase().as_str() {
        "buy" => Ok(Side::Buy),
        "sell" => Ok(Side::Sell),
        other => Err(Status::invalid_argument(format!("invalid side: {other}"))),
    }
}

fn parse_order_type(raw: &str) -> Result<OrderType, Status> {
    match raw.to_lowercase().as_str() {
        "limit" => Ok(OrderType::Limit),
        "market" => Ok(OrderType::Market),
        other => Err(Status::invalid_argument(format!("invalid order_type: {other}"))),
    }
}

fn side_name(side: Side) -> &'static str {
    match side {
        Side::Buy => "buy",
        Side::Sell => "sell",
    }
}

fn order_type_name(ot: OrderType) -> &'static str {
    match ot {
        OrderType::Limit => "limit",
        OrderType::Market => "market",
    }
}

fn status_name(status: OrderStatus) -> &'static str {
    match status {
        OrderStatus::New => "NEW",
        OrderStatus::PartiallyFilled => "PARTIALLY_FILLED",
        OrderStatus::Filled => "FILLED",
        OrderStatus::Cancelled => "CANCELLED",
        OrderStatus::Rejected => "REJECTED",
    }
}

// ── Per-symbol registry ────────────────────────────────────────────────────

struct SharedEngine {
    inner: Mutex<MatchingEngine>,
    /// Broadcast channel for maker/taker fill updates to subscribed clients.
    fills: broadcast::Sender<pb::FillEvent>,
}

struct Registry {
    engines: RwLock<HashMap<String, Arc<SharedEngine>>>,
}

impl Registry {
    fn get_or_create(self: &Arc<Registry>, symbol: &str) -> Arc<SharedEngine> {
        if let Some(engine) = self.engines.read().unwrap().get(symbol) {
            return engine.clone();
        }
        let (tx, _rx) = broadcast::channel(16);
        let engine = Arc::new(SharedEngine {
            inner: Mutex::new(MatchingEngine::new(symbol.to_string())),
            fills: tx,
        });
        let mut map = self.engines.write().unwrap();
        map.entry(symbol.to_string()).or_insert(engine).clone()
    }

    fn get(self: &Arc<Registry>, symbol: &str) -> Option<Arc<SharedEngine>> {
        self.engines.read().unwrap().get(symbol).cloned()
    }

    fn remove(self: &Arc<Registry>, symbol: &str) {
        self.engines.write().unwrap().remove(symbol);
    }
}

// ── Message mapping helpers ────────────────────────────────────────────────

fn trade_to_pb(trade: &Trade) -> pb::Trade {
    pb::Trade {
        id: trade.id,
        buy_order_id: trade.buy_order_id,
        sell_order_id: trade.sell_order_id,
        price: trade.price,
        quantity: trade.quantity,
        timestamp: trade.timestamp,
    }
}

fn fill_to_pb(fill: &FillUpdate) -> pb::Fill {
    pb::Fill {
        order_id: fill.order_id,
        filled_qty: fill.filled_qty,
        avg_price: fill.avg_price,
    }
}

// ── Service implementation ─────────────────────────────────────────────────

struct MatchingServiceImpl {
    registry: Arc<Registry>,
}

#[tonic::async_trait]
impl MatchingEngineSvc for MatchingServiceImpl {
    type SubscribeFillEventsStream =
        std::pin::Pin<Box<dyn tokio_stream::Stream<Item = Result<pb::FillEvent, Status>> + Send + 'static>>;

    async fn create_engine(
        &self,
        request: Request<pb::CreateEngineRequest>,
    ) -> Result<Response<pb::EngineAck>, Status> {
        let req = request.into_inner();
        if req.symbol.trim().is_empty() {
            return Err(Status::invalid_argument("symbol is required"));
        }
        self.registry.get_or_create(&req.symbol);
        Ok(Response::new(pb::EngineAck {
            symbol: req.symbol,
            status: "ready".to_string(),
        }))
    }

    async fn destroy_engine(
        &self,
        request: Request<pb::DestroyEngineRequest>,
    ) -> Result<Response<pb::Empty>, Status> {
        let req = request.into_inner();
        self.registry.remove(&req.symbol);
        Ok(Response::new(pb::Empty {}))
    }

    async fn submit_order(
        &self,
        request: Request<pb::SubmitOrderRequest>,
    ) -> Result<Response<pb::SubmitOrderResponse>, Status> {
        let req = request.into_inner();
        if req.symbol.trim().is_empty() {
            return Err(Status::invalid_argument("symbol is required"));
        }
        let side = parse_side(&req.side)?;
        let order_type = parse_order_type(&req.order_type)?;

        let engine = self.registry.get_or_create(&req.symbol);
        let limits = BalanceLimits {
            base: req.available_base,
            quote: req.available_quote,
        };
        let order = Order::new(
            0,
            req.price,
            req.quantity,
            side,
            order_type,
            req.user_id,
        );

        let outcome = engine.inner.lock().unwrap().submit_order_with_limits(order, limits);

        match outcome {
            Ok(result) => {
                let trades = result.trades.iter().map(trade_to_pb).collect();
                let fills: Vec<pb::Fill> = result.fills.iter().map(fill_to_pb).collect();

                // Broadcast fill updates after the matching lock is released.
                for fill in &result.fills {
                    let _ = engine.fills.send(pb::FillEvent {
                        symbol: req.symbol.clone(),
                        order_id: fill.order_id,
                        filled_qty: fill.filled_qty,
                        avg_price: fill.avg_price,
                    });
                }

                Ok(Response::new(pb::SubmitOrderResponse {
                    status: status_name(result.status).to_string(),
                    order_id: result.order_id,
                    side: side_name(side).to_string(),
                    order_type: order_type_name(order_type).to_string(),
                    price: req.price,
                    quantity: req.quantity,
                    filled: result.filled,
                    trades,
                    fills,
                    error: String::new(),
                }))
            }
            Err(err) => Ok(Response::new(pb::SubmitOrderResponse {
                status: "REJECTED".to_string(),
                order_id: 0,
                side: side_name(side).to_string(),
                order_type: order_type_name(order_type).to_string(),
                price: req.price,
                quantity: req.quantity,
                filled: 0.0,
                trades: Vec::new(),
                fills: Vec::new(),
                error: err,
            })),
        }
    }

    async fn cancel_order(
        &self,
        request: Request<pb::CancelOrderRequest>,
    ) -> Result<Response<pb::CancelOrderResponse>, Status> {
        let req = request.into_inner();
        let Some(engine) = self.registry.get(&req.symbol) else {
            // Unknown symbol / after restart: treat as tolerable (nothing to cancel).
            return Ok(Response::new(pb::CancelOrderResponse {
                ok: false,
                error: String::new(),
            }));
        };
        let cancelled = engine.inner.lock().unwrap().cancel_order(req.order_id);
        Ok(Response::new(pb::CancelOrderResponse {
            ok: cancelled.is_some(),
            error: String::new(),
        }))
    }

    async fn snapshot(
        &self,
        request: Request<pb::SnapshotRequest>,
    ) -> Result<Response<pb::SnapshotResponse>, Status> {
        let req = request.into_inner();
        let engine = self
            .registry
            .get(&req.symbol)
            .ok_or_else(|| Status::not_found(format!("unknown symbol: {}", req.symbol)))?;

        let depth = req.depth.max(0) as usize;
        let (bids, asks) = engine.inner.lock().unwrap().snapshot(depth);

        let best_bid = bids.first().map(|(p, _)| *p).unwrap_or(0.0);
        let best_ask = asks.first().map(|(p, _)| *p).unwrap_or(0.0);
        let spread = if best_bid > 0.0 && best_ask > 0.0 {
            best_ask - best_bid
        } else {
            0.0
        };

        Ok(Response::new(pb::SnapshotResponse {
            symbol: req.symbol,
            best_bid,
            best_ask,
            spread,
            bids: bids
                .into_iter()
                .map(|(price, quantity)| pb::Level { price, quantity })
                .collect(),
            asks: asks
                .into_iter()
                .map(|(price, quantity)| pb::Level { price, quantity })
                .collect(),
        }))
    }

    async fn trade_count(
        &self,
        request: Request<pb::SymbolRequest>,
    ) -> Result<Response<pb::TradeCountResponse>, Status> {
        let req = request.into_inner();
        let engine = self
            .registry
            .get(&req.symbol)
            .ok_or_else(|| Status::not_found(format!("unknown symbol: {}", req.symbol)))?;
        let count = engine.inner.lock().unwrap().book.trade_count;
        Ok(Response::new(pb::TradeCountResponse { count }))
    }

    async fn get_trades(
        &self,
        request: Request<pb::TradesRequest>,
    ) -> Result<Response<pb::TradesResponse>, Status> {
        let req = request.into_inner();
        let engine = self
            .registry
            .get(&req.symbol)
            .ok_or_else(|| Status::not_found(format!("unknown symbol: {}", req.symbol)))?;
        let limit = req.limit.max(0) as usize;
        let trades = engine
            .inner
            .lock()
            .unwrap()
            .get_trades(limit)
            .iter()
            .map(trade_to_pb)
            .collect();
        Ok(Response::new(pb::TradesResponse { trades }))
    }

    async fn subscribe_fill_events(
        &self,
        request: Request<pb::SymbolRequest>,
    ) -> Result<Response<Self::SubscribeFillEventsStream>, Status> {
        let req = request.into_inner();
        let engine = self
            .registry
            .get(&req.symbol)
            .ok_or_else(|| Status::not_found(format!("unknown symbol: {}", req.symbol)))?;
        let receiver = engine.fills.subscribe();
        let stream = BroadcastStream::new(receiver).map(|item| {
            item.map_err(|_| Status::internal("fill event channel lagged; dropping subscriber"))
        });
        Ok(Response::new(Box::pin(stream)))
    }
}

// ── Entrypoint ────────────────────────────────────────────────────────────

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    // rustls 0.23：进程级 CryptoProvider 必须显式安装，否则首个 TLS 握手会 panic。
    let _ = rustls::crypto::ring::default_provider().install_default();

    let registry = Arc::new(Registry {
        engines: RwLock::new(HashMap::new()),
    });
    let service = MatchingServiceImpl { registry };

    // 行情订阅：订阅表由 Go 侧 WatchSymbols 下发（为空时循环空转等待）。
    let feed = Arc::new(Feed::new());
    feed.clone().spawn();
    let exit_svc = ExitServiceImpl::new(Some(feed.clone()));

    let bind = std::env::var("MATCHING_BIND").unwrap_or_else(|_| "0.0.0.0:50051".into());
    let addr: std::net::SocketAddr = bind.parse()?;

    println!("xt matching gRPC service listening on {addr}");

    tonic::transport::Server::builder()
        .add_service(MatchingEngineServer::new(service))
        .add_service(ExitEngineServer::new(exit_svc))
        .serve_with_shutdown(addr, async {
            let _ = tokio::signal::ctrl_c().await;
            println!("shutting down matching gRPC service");
        })
        .await?;

    Ok(())
}
