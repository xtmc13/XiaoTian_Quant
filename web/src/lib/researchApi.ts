import { api } from '@/lib/api'

// ── 半神/半木夏 MACD 背离 研究接口 ──

export interface SemiPeak {
  t: number
  hist: number
  price: number
  side: string
}

export interface SemiSetup {
  direction: 'long' | 'short'
  pivot1: SemiPeak
  pivot2: SemiPeak
  triggered: boolean
  trigger_t: number
  trigger_idx: number
  bars_since: number
  entry: number
  stop: number
  r: number
  risk_pct: number
  expired: boolean
  hist_now: number
  hist_prev: number
  need_hist: number
  note: string
}

export interface SemiScanItem {
  symbol: string
  price: number
  atr13: number
  hist: number[]
  times: number[]
  higher_trend: 'up' | 'down' | 'flat' | 'unknown'
  higher_interval: string
  state: 'long_trigger' | 'short_trigger' | 'long_watch' | 'short_watch' | 'long_expired' | 'short_expired' | 'none'
  peaks: SemiPeak[]
  setup?: SemiSetup
  updated_at: number
  error?: string
}

export interface SemiBacktestRow {
  symbol: string
  interval: string
  filter: string
  peaks: number
  signals: number
  win_rate: number
  pf10: number
  pf4: number
  mean10: number
  days: number
}

export interface SemiDivergenceResponse {
  interval: string
  higher_interval: string
  macd: { fast: number; slow: number; signal: number; pivot: number; ratio: number; trigger: number }
  backtest: SemiBacktestRow[]
  items: SemiScanItem[]
  scanned_at: number
}

export const semiDivergenceApi = {
  scan: (params: { interval?: string; symbols?: string } = {}) =>
    api.get<SemiDivergenceResponse>('/research/semi-divergence', { params }),
}

// ── Edge 图谱（策略证据 × 当前适配度） ──

export interface EdgeMarket {
  symbol: string
  price: number
  funding_rate: number
  funding_annual: number
  next_funding_time: number
  trend: 'up' | 'down' | 'flat' | 'unknown'
  ema_dev_pct: number
  atr_pct: number
  atr_percentile: number
  rsi14: number
  change_24h_pct: number
  error?: string
}

export interface EdgeItem {
  key: string
  name: string
  thesis: string
  evidence: number
  evidence_note: string
  source: string
  effort: number
  capital_floor: string
  landing: string
  verdict: string
  score: number
  score_note: string
}

export interface EdgeRadarResponse {
  generated_at: number
  market: EdgeMarket[]
  edges: EdgeItem[]
  note: string
}

export const edgeRadarApi = {
  get: (params: { symbols?: string } = {}) => api.get<EdgeRadarResponse>('/research/edge-radar', { params }),
}

// ── 清算瀑布实时强平流 ──

export interface LiqBucket {
  minute: number
  buy: number
  sell: number
  buy_n: number
  sell_n: number
}

export interface LiqSymbol {
  symbol: string
  one_min: number
  five_min: number
  hour: number
  baseline: number
  ratio: number
  state: 'normal' | 'elevated' | 'cascade'
  dominant: 'buy' | 'sell'
  buy_share: number
  buckets: LiqBucket[]
  events_24h: number
}

export interface LiqSource {
  name: string
  connected: boolean
  msgs: number
  events: number
  last_msg: number
  err?: string
}

export interface LiqSnapshot {
  enabled: boolean
  connected: boolean
  last_msg: number
  events: number
  items: LiqSymbol[]
  sources?: LiqSource[]
  updated_at: number
  message?: string
}

export const liquidationApi = {
  get: (params: { symbols?: string } = {}) => api.get<LiqSnapshot>('/research/liquidation', { params }),
}
