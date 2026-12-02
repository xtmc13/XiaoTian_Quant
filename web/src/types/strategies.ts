import type { BacktestResult } from './bots'

export interface StrategyConfig {
  id: string
  name: string
  category: 'contract' | 'spot' | 'grid' | 'freqtrade'
  strategy_type: string
  coin: string
  direction: 'long' | 'short' | 'dual'
  leverage: number
  status: 'draft' | 'running' | 'paused' | 'stopped'
  config_json: string
  created_at: number
  updated_at: number
}

export interface StrategyItem {
  id: string
  name: string
  strategy_name?: string
  symbol?: string
  status: 'running' | 'stopped' | 'error' | 'paused' | 'detecting'
  mode?: 'signal' | 'script' | 'bot' | 'live' | 'paper'
  strategy_mode?: 'signal' | 'script' | 'bot' | 'live' | 'paper'
  type?: string
  group_id?: string
  group_name?: string
  initial_capital?: number
  current_equity?: number
  total_pnl?: number
  realized_pnl?: number
  unrealized_pnl?: number
  total_pnl_percent?: number
  /** 策略级占用保证金（合约=名义/杠杆；现货=投入本金）。 */
  margin?: number
  /** 当前持仓名义价值（数量 × 均价）。 */
  notional?: number
  /** 成交账本逐笔双边计提的手续费合计（paper 口径真实值）。 */
  total_fees?: number
  /** 资金费；paper 未结算，真实为 0。 */
  funding_fee?: number
  /** 维持保证金率（contract_defaults 配置默认，非交易所账户实时值）。 */
  maintenance_margin_rate?: number
  /** 按配置 mmr + 账本均价/杠杆推算的强平价，非账户实时值。 */
  liquidation_price?: number
  /** 上述费用与风控字段的来源/口径说明，由 gateway 透出。 */
  risk_data_source?: string
  /** ── 交易所口径（全仓 cross，2026-12-01 接入 /fapi/v2/account + positionRisk）── */
  account_equity?: number
  account_wallet_balance?: number
  account_available_balance?: number
  account_initial_margin?: number
  account_maint_margin?: number
  account_margin_ratio?: number
  /** 真实保证金占用率（初始保证金 ÷ 账户权益 × 100）。 */
  margin_usage_pct?: number
  /** 真实强平距离（|强平价 − 标记价| ÷ 标记价 × 100）。 */
  dist_to_liq_pct?: number
  /** liquidation_price 的来源："exchange" 为交易所实时值，缺省为按配置推算。 */
  liquidation_price_source?: string
  /** 交易所快照时刻（RFC3339）。 */
  risk_snapshot_at?: string
  leverage?: number
  timeframe?: string
  trade_direction?: 'long' | 'short' | 'both' | 'dual'
  market_type?: 'swap' | 'spot'
  market_category?: string
  indicator_name?: string
  exchange_id?: string
  created_at?: string
  updated_at?: string
  order_count?: number
  first_order_amount?: number
  add_position_spread?: number
  add_position_callback?: number
  take_profit_ratio?: number
  profit_callback?: number
  take_profit_method?: string
  tp_mode?: 'static' | 'moving' | string
  open_indicator?: string
  add_position_indicator?: string
  waterfall_protection?: number
  open_double?: boolean
  trend_indicator?: boolean
  trend_timeframe?: string
  follow_trend?: boolean
  burn_cut?: { enabled: boolean; dual_burn_start: number; global_burn_start: number } | boolean
  close_add_position?: boolean
  trade_count_mode?: 'single' | 'cycle'
  strategy_code?: string
  ai_generated?: boolean
  strategy_type?: string
  config_json?: string
  category?: 'contract' | 'spot' | 'grid' | 'freqtrade'
  coin?: string
  direction?: 'long' | 'short' | 'dual'
  execution_mode?: 'live' | 'paper' | 'signal'
  notification_config?: { channels: string[]; targets: Record<string, unknown> }
  trading_config?: Record<string, unknown>
  add_positions?: AddPositionItem[]
  moving_take_profit_tiers?: MovingTPTier[]
  stop_loss_type?: 'ratio' | 'amount' | 'price'
  open_indicator_period?: string
  add_position_indicator_period?: string
  reverse_take_profit_period?: string
  first_order_multiplier?: number
  burn_global_enabled?: boolean
  burn_global_threshold?: number
  burn_dual_enabled?: boolean
  burn_dual_threshold?: number
}

export interface StrategyTemplate {
  id: string
  name: string
  category: string
  description?: string
  default_config?: Record<string, unknown>
}

export interface StrategyParamDef {
  name: string
  type: 'int' | 'float' | 'string' | 'bool' | 'enum'
  default: unknown
  min?: number
  max?: number
  step?: number
  options?: string[]
  category?: string
  label?: string
  description?: string
}

export interface StrategyParamDefs {
  type: string
  params: StrategyParamDef[]
}

export interface StrategyRanking {
  strategy_id: string
  name: string
  score: number
  win_rate?: number
  profit_factor?: number
  sharpe?: number
  total_return?: number
  max_drawdown?: number
  pnl?: number
  symbol?: string
  trades?: number
  [key: string]: unknown
}

export interface StrategyLog {
  id: string
  strategy_id: string
  level: 'info' | 'warning' | 'error'
  message: string
  created_at: string
}

export interface StrategyGlobalConfig {
  [key: string]: unknown
}

export interface HyperoptJob {
  id: string
  strategy_type: string
  symbol: string
  interval: string
  status: 'running' | 'completed' | 'failed' | 'cancelled'
  best_score: number
  best_params: Record<string, unknown>
  trials_completed: number
  total_trials: number
  created_at: number
  updated_at: number
  [key: string]: unknown
}

export interface HyperoptSpace {
  name: string
  type: string
  low?: number
  high?: number
  choices?: string[]
}

export interface HyperoptEpoch {
  id: string
  user_id: number
  job_id: string
  strategy_id: string
  trial_id: number
  params: Record<string, unknown>
  metrics: Record<string, number>
  loss: number
  loss_name: string
  applied: boolean
  applied_at?: number
  created_at: number
}

export interface HyperoptEpochApplyResult {
  status: string
  epoch_id: string
  strategy_id: string
  diff: Record<string, { old: unknown; new: unknown }>
}

export interface BacktestRequest {
  strategy_id?: string
  symbol: string
  start_date?: string
  end_date?: string
  initial_capital?: number
  initial_balance?: Record<string, number>
  timeframe?: string
  interval?: string
  strategy_type?: string
  market_type?: 'spot' | 'swap'
  script_code?: string
  from?: string
  to?: string
  params?: Record<string, unknown>
  leverage?: number
  direction?: 'long' | 'short' | 'dual' | 'both'
  order_count?: number
  first_order_amount?: number
  add_position_spread?: number
  add_position_callback?: number
  take_profit_ratio?: number
  profit_callback?: number
  trade_count_mode?: 'single' | 'cycle'
  open_indicator?: string
  add_position_indicator?: string
  waterfall_protection?: number
  open_double?: boolean
  trend_indicator?: boolean
  trend_timeframe?: string
  take_profit_method?: string
  tp_mode?: 'static' | 'moving' | string
  reverse_take_profit?: boolean
  reverse_stop_loss?: boolean
  follow_trend?: boolean
  follow_trend_max?: number
  burn_cut?: { enabled: boolean; dual_burn_start: number; global_burn_start: number } | boolean
  custom_reduce?: boolean
  online_order_limit?: number
  profit_protection?: boolean
  close_add_position?: boolean
  stop_loss_ratio?: number
  stop_loss_amount?: number
  stop_loss_price?: number
  first_order_price?: number
  entry_pullback_enabled?: boolean
  entry_pullback_ratio?: number
  entry_pullback_timeout_sec?: number
  add_positions?: AddPositionItem[]
  moving_take_profit_tiers?: MovingTPTier[]
  stop_loss_type?: 'ratio' | 'amount' | 'price'
  open_indicator_period?: string
  add_position_indicator_period?: string
  reverse_take_profit_period?: string
  first_order_multiplier?: number
  burn_global_enabled?: boolean
  burn_global_threshold?: number
  burn_dual_enabled?: boolean
  burn_dual_threshold?: number
}

export interface AddPositionItem {
  order: number
  multiplier: number
  spread: number
  callback: number
  emaEnabled?: boolean
}

export interface MovingTPTier {
  ratio: number
  drawback: number
}

/** 运行中策略的实时状态（GET /strategies/configs/:id/runtime 的 status 字段）。 */
export interface StrategyRuntimeStatus {
  running?: boolean
  in_position?: boolean
  direction?: string
  entry_price?: number
  avg_entry_price?: number
  quantity?: number
  position_qty?: number
  position_cost?: number
  bars_collected?: number
  filled_orders?: number
  current_tier?: number
  add_positions_triggered?: number
  pending_add_count?: number
  total_add_tiers?: number
  order_count?: number
  loops_executed?: number
  waterfall_paused?: boolean
  tp_mode?: string
  last_signal_time?: number
  last_signal_direction?: string
  /** G1 手动操控（CRA 引擎才透出，键存在性=支持手动操控的识别口径）。 */
  add_position_enabled?: boolean
  /** close_all 后暂停新开仓（重启策略恢复）。 */
  entry_paused?: boolean
  /** 本循环已成交的手动补仓笔数（不计自动阶梯）。 */
  manual_add_count?: number
  /** H4：在途平仓形态（仅在途时透出）：tail/head_tail/reverse_tp/reverse_sl/
      burn_dual/burn_global/manual_reduce/manual_close。 */
  pending_close_kind?: string
  /** 本轮持仓首笔成交时刻（Unix 毫秒）：CRA 引擎在仓时透出，聚合重建/
      重启恢复无逐笔时刻则无此键（前端「在仓时长」显示「—」，不编时长）。 */
  position_open_time?: number
}

/** GET /strategies/configs/:id/runtime 响应体。 */
export interface StrategyRuntimeResponse {
  status: StrategyRuntimeStatus | null
  price: number
  /** 现价来源：ws=WS ticker 新鲜缓存；kline=策略工作周期 K 线最新收盘（WS 无订阅/断连回落）；rest=前两者皆无时 REST 短超时探针兜底；取不到价时无此键。 */
  price_source?: 'ws' | 'kline' | 'rest'
  config: Record<string, unknown>
  /** 现价到下一档未触发补仓档位的距离百分比（可计算才返回）。 */
  next_add_distance_pct?: number
  /** 静态止盈目标价距离百分比（moving 模式不返回）。 */
  take_profit_distance_pct?: number
}

/** G1 手动操控请求体（POST /strategies/configs/:id/manual-action）。 */
export interface StrategyManualActionRequest {
  action: 'close_all' | 'add_position' | 'toggle_add_position' | 'reduce_position'
  /** add_position：补仓保证金金额（USDT）。 */
  amount?: number
  /** reduce_position：减仓数量（与 ratio 二选一）。 */
  qty?: number
  /** reduce_position：减仓比例 0<r<1（与 qty 二选一）。 */
  ratio?: number
  /** toggle_add_position：显式目标态（缺省=翻转）。 */
  enabled?: boolean
}

/** G1 手动操控响应：detail 为后端人类可读口径（toast 透出）。 */
export interface StrategyManualActionResponse {
  status: string
  detail?: string
  result?: Record<string, unknown>
}

export interface StrategyBatchItemResult {
  id: string
  name: string
  ok: boolean
  error?: string
}

/** 批量启停响应：per-item 结果 + 成功/失败计数。 */
export interface StrategyBatchResult {
  status: string
  results: StrategyBatchItemResult[]
  started?: number
  stopped?: number
  failed: number
}

export interface MartinConfig {
  id?: string
  name: string
  strategy_type: 'martin'
  first_order_amount: number
  order_count: number
  add_position_spread: number
  add_position_callback: number
  take_profit_ratio: number
  profit_callback: number
  double_first_order: boolean
  loop_type: 'single' | 'cycle'
  loop_count: number
  enable_add_position: boolean
  flash_crash_protection: number
  max_layers?: number
  max_total_budget?: number
  symbol?: string
  leverage?: number
  direction?: 'long' | 'short' | 'dual'
  created_at?: string
  updated_at?: string
}

export interface WallStreetConfig {
  id?: string
  name: string
  strategy_type: 'wallstreet'
  first_order_amount: number
  order_count: number
  add_position_spread: number
  add_position_callback: number
  take_profit_ratio: number
  profit_callback: number
  double_first_order: boolean
  loop_type: 'single' | 'cycle'
  loop_count: number
  enable_add_position: boolean
  flash_crash_protection: number
  max_layers?: number
  max_total_budget?: number
  symbol?: string
  leverage?: number
  direction?: 'long' | 'short' | 'dual'
  created_at?: string
  updated_at?: string
}

export type StrategyConfigUnion = MartinConfig | WallStreetConfig

export interface IndicatorItem {
  id: number
  name: string
  description?: string
  pricing_type: 'free' | 'paid'
  price: number
  vip_free?: boolean
  score?: number
  sample_size?: number
  total_return?: number
  sharpe?: number
  max_drawdown?: number
  applicable_symbols?: string[]
  applicable_timeframes?: string[]
  author: {
    username: string
    nickname?: string
    avatar?: string
  }
  purchase_count?: number
  avg_rating?: number
  view_count?: number
  created_at?: string
  is_purchased?: boolean
  is_own?: boolean
  review_status?: string
  status?: string
  revenue?: number
  rating_count?: number
  updated_at?: string
  [key: string]: unknown
}

export interface IndicatorComment {
  id: number
  rating: number
  content: string
  created_at: number
  user_nickname: string
}

export interface IndicatorDetail {
  id: number
  name: string
  description?: string
  code?: string
  symbol?: string
  interval?: string
  pricing_type: 'free' | 'paid'
  price: number
  score?: number
  total_return?: number
  sharpe?: number
  max_drawdown?: number
  win_rate?: number
  profit_factor?: number
  sample_size?: number
  applicable_symbols?: string[]
  applicable_timeframes?: string[]
  author_id: number
  author_name: string
  purchase_count: number
  avg_rating: number
  rating_count: number
  view_count: number
  created_at: number
  is_purchased: boolean
  is_own: boolean
  [key: string]: unknown
}

export interface IndicatorParseResult {
  success: boolean
  params?: Record<string, unknown>
  error?: string
}

export interface IndicatorValidateResult {
  success: boolean
  error?: string
  params?: Record<string, unknown>
  data?: Record<string, unknown>
  hints?: { severity: string; code: string; params: Record<string, unknown> }[]
}

export interface IndicatorRunResult {
  success: boolean
  result?: Record<string, unknown>
  data?: Record<string, unknown>
  best_params?: Record<string, unknown>
  error?: string
  [key: string]: unknown
}

export interface IndicatorAIGenerateResult {
  success: boolean
  code?: string
  error?: string
}

export interface IndicatorBacktestResult {
  success: boolean
  result?: Record<string, unknown>
  error?: string
  [key: string]: unknown
}

export type CommunityIndicatorItem = IndicatorItem

export interface KPIScore {
  total_score: number
  return_score: number
  sharpe_score: number
  stability_score: number
  popularity_score: number
  overfit_penalty: number
}

export interface OverfitResult {
  score: number
  risk_level: 'low' | 'medium' | 'high' | 'insufficient_data'
  in_sample_return: number
  out_sample_return: number
  return_ratio: number
  stability_score: number
}

export interface StrategyCommunityItem {
  id: number
  name: string
  description?: string
  author: string
  author_name?: string
  author_id: number
  rating: number
  rating_count: number
  download_count: number
  tags: string[]
  created_at: string
  updated_at?: string
  total_return?: number
  sharpe_ratio?: number
  max_drawdown?: number
  win_rate?: number
  total_trades?: number
  profit_factor?: number
  comment_count?: number
  view_count?: number
  kpi_score?: KPIScore
  overfit_risk?: OverfitResult
}

export interface StrategyCommunityDetail extends StrategyCommunityItem {
  code?: string
  params?: Record<string, unknown>
  backtest_result?: BacktestResult
  comments?: CommunityComment[]
}

export interface CommunityComment {
  id: number
  user: string
  rating: number
  content: string
  created_at: string
  [key: string]: unknown
}

export interface LeaderboardEntry {
  rank: number
  strategy_id: string
  name: string
  author: string
  total_return: number
  sharpe: number
  win_rate: number
  subscribers: number
  kpi_score?: KPIScore
  overfit_risk?: OverfitResult
  max_drawdown?: number
  download_count?: number
  comment_count?: number
  rating_count?: number
}

export interface PairlistWhitelist {
  whitelist: string[]
  exchange?: string
  quote_asset?: string
  generated_at: string
}

export interface PairlistConfig {
  producers: { name: string; params: Record<string, unknown> }[]
  filters: { name: string; params: Record<string, unknown> }[]
  [key: string]: unknown
}

/* ── 组合策略（/combos）—— 逐字段对齐 gateway ComboConfig/ComboMember/Signal ── */

export type ComboAggregationMode = 'vote' | 'weighted' | 'unanimous'

export interface ComboMember {
  strategy_name: string
  weight: number
  enabled: boolean
}

export interface ComboConfig {
  id: string
  user_id: number
  name: string
  symbol: string
  members: ComboMember[]
  aggregation_mode: ComboAggregationMode
  status: string
  created_at: number
  updated_at: number
}

export interface ComboSignal {
  symbol: string
  direction: string
  strength: number
  strategy: string
  reason: string
  timestamp: number
}

export interface ComboPayload {
  name: string
  symbol: string
  members: ComboMember[]
  aggregation_mode: ComboAggregationMode
}
