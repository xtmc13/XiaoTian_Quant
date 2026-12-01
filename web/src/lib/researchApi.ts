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
