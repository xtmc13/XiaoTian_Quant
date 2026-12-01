import type { StrategyItem, StrategyRuntimeResponse } from '@/types'

/**
 * 持仓单一快照模型（Single Source of Truth）。
 *
 * 背景：资金汇总卡读 GET /strategies 列表项，运行面板每 5s 轮询 runtime 接口，
 * 两路数据各自取数、各自格式化，导致同屏字段时点错位、精度不一、口径不明。
 * 本模块把两路真实上报数据合成一份快照，所有展示值由纯函数派生。
 *
 * 硬约束（对齐「消除 mock / virtual 数据」）：
 * 1. 后端未上报的字段一律为 null，禁止填 0 或任何估算值；
 * 2. null 与 0 严格区分——0 是有效账本值（如已实现盈亏为 0），null 是「未上报」；
 * 3. 强平价 / 维持保证金率 / 手续费 / 资金费由 gateway 按成交账本与配置 mmr
 *    透出（StrategyItem.total_fees / funding_fee / liquidation_price /
 *    maintenance_margin_rate）；未上报时为 null，展示层渲染「—」。强平价与
 *    维持保证金率是「按配置 mmr 推算」而非交易所账户实时值，来源见 risk_data_source。
 *
 * 后端账本口径（沿用 gateway StrategyPaperPnL 同账本）：
 * - 已实现盈亏 = 历史平仓扣费后净额（平仓手续费归已实现）
 * - 浮动盈亏   = 在仓扣费后净额（开仓手续费摊入浮动），不是纯价格盈亏
 * - 权益       = 保证金 + 已实现净额 + 浮动净额
 * - 名义仓位   = 数量 × 均价（不是数量 × 现价）
 * - 收益率     = (权益 − 保证金) ÷ 保证金
 */

/** 勾稽差额超过该阈值即认为两个数据源不同步（金额单位 USDT / 百分点）。 */
export const DRIFT_EPSILON = 0.01

export interface PositionSnapshot {
  /** 快照生成时刻，来自 react-query 的 dataUpdatedAt；仅用于标注新鲜度，不参与计算。 */
  capturedAt: number
  /** 交易对，仅用于状态条展示，不参与计算。 */
  symbol: string | null
  /** 资金账本：GET /strategies 列表项。 */
  margin: number | null
  notional: number | null
  equity: number | null
  realizedPnl: number | null
  unrealizedPnl: number | null
  totalPnlPercent: number | null
  /** 持仓与行情：GET /strategies/configs/:id/runtime。 */
  qty: number | null
  avgPrice: number | null
  markPrice: number | null
  priceSource: StrategyRuntimeResponse['price_source'] | null
  side: 'long' | 'short' | null
  inPosition: boolean | null
  leverage: number | null
  isContract: boolean
  /** 账本真实费用与按配置 mmr 推算的风控值；后端未上报则为 null，禁止伪造。 */
  liquidationPrice: number | null
  maintenanceMarginRate: number | null
  totalFees: number | null
  fundingFee: number | null
  /** gateway 透出的口径/来源说明，用于区分推算值与账户实时值。 */
  riskDataSource: string | null
  /** ── 交易所口径（全仓）：账户级真实值，未接入/未上报时为 null ── */
  accountEquity: number | null
  accountInitialMargin: number | null
  accountMaintMargin: number | null
  /** 真实保证金占用率（%）：初始保证金 ÷ 账户权益。 */
  marginUsagePct: number | null
  /** 真实距强平（%）：|强平价 − 标记价| ÷ 标记价。 */
  distToLiqPct: number | null
  /** "exchange"=交易所实时值；null=按配置 mmr 推算。 */
  liquidationPriceSource: string | null
  riskSnapshotAt: string | null
}

export interface PositionConsistency {
  /** 上报名义仓位 − 数量×均价。 */
  notionalGap: number | null
  /** 上报权益 −（保证金 + 已实现 + 浮动）。 */
  equityGap: number | null
  /** 浮动净额 − 纯价格盈亏，即被摊进浮亏的开仓费用（推算值，非伪造值）。 */
  impliedFees: number | null
  /** 上报 total_pnl_percent − 按权益反推的保证金口径收益率。 */
  roiGap: number | null
  hasDrift: boolean
}

export interface PositionMetrics {
  /** 纯价格盈亏 = side × (现价 − 均价) × 数量。 */
  purePricePnl: number | null
  notionalFromQtyAvg: number | null
  notionalFromQtyMark: number | null
  /** 净盈亏 = 权益 − 保证金。 */
  netPnl: number | null
  roiOnMargin: number | null
  roiOnNotional: number | null
  /** 保证金率 = 占用保证金 ÷ 名义仓位。 */
  marginRate: number | null
  consistency: PositionConsistency
}

function pickNumber(...values: Array<number | null | undefined>): number | null {
  for (const v of values) {
    if (typeof v === 'number' && Number.isFinite(v)) return v
  }
  return null
}

export function buildSnapshot(
  strategy: StrategyItem,
  runtime: StrategyRuntimeResponse | null,
  capturedAt: number = Date.now()
): PositionSnapshot {
  const st = runtime?.status ?? null
  const rawDirection = (st?.direction ?? '').toLowerCase()
  const isContract = strategy.market_type !== 'spot' && strategy.category !== 'spot'

  return {
    capturedAt,
    symbol: strategy.symbol ?? null,
    margin: pickNumber(strategy.margin, strategy.initial_capital),
    notional: pickNumber(strategy.notional),
    equity: pickNumber(strategy.current_equity),
    realizedPnl: pickNumber(strategy.realized_pnl),
    unrealizedPnl: pickNumber(strategy.unrealized_pnl),
    totalPnlPercent: pickNumber(strategy.total_pnl_percent),
    qty: pickNumber(st?.position_qty, st?.quantity),
    avgPrice: pickNumber(st?.avg_entry_price, st?.entry_price),
    markPrice: runtime && runtime.price > 0 ? runtime.price : null,
    priceSource: runtime?.price_source ?? null,
    side: rawDirection === 'short' ? 'short' : rawDirection === 'long' ? 'long' : null,
    inPosition: st?.in_position ?? null,
    leverage: pickNumber(strategy.leverage),
    isContract,
    liquidationPrice: pickNumber(strategy.liquidation_price),
    maintenanceMarginRate: pickNumber(strategy.maintenance_margin_rate),
    totalFees: pickNumber(strategy.total_fees),
    fundingFee: pickNumber(strategy.funding_fee),
    riskDataSource: strategy.risk_data_source ?? null,
    accountEquity: pickNumber(strategy.account_equity),
    accountInitialMargin: pickNumber(strategy.account_initial_margin),
    accountMaintMargin: pickNumber(strategy.account_maint_margin),
    marginUsagePct: pickNumber(strategy.margin_usage_pct),
    distToLiqPct: pickNumber(strategy.dist_to_liq_pct),
    liquidationPriceSource: strategy.liquidation_price_source ?? null,
    riskSnapshotAt: strategy.risk_snapshot_at ?? null,
  }
}

export function derivePositionMetrics(s: PositionSnapshot): PositionMetrics {
  const sideSign = s.side === 'short' ? -1 : 1

  const purePricePnl =
    s.qty != null && s.avgPrice != null && s.markPrice != null
      ? sideSign * (s.markPrice - s.avgPrice) * s.qty
      : null
  const notionalFromQtyAvg = s.qty != null && s.avgPrice != null ? s.qty * s.avgPrice : null
  const notionalFromQtyMark = s.qty != null && s.markPrice != null ? s.qty * s.markPrice : null
  const impliedFees =
    s.unrealizedPnl != null && purePricePnl != null ? s.unrealizedPnl - purePricePnl : null

  const netPnl = s.equity != null && s.margin != null ? s.equity - s.margin : null
  const roiOnMargin =
    s.margin != null && s.margin > 0 && s.equity != null
      ? ((s.equity - s.margin) / s.margin) * 100
      : null
  const roiOnNotional =
    s.notional != null && s.notional > 0 && netPnl != null ? (netPnl / s.notional) * 100 : null
  const marginRate =
    s.notional != null && s.notional > 0 && s.margin != null ? (s.margin / s.notional) * 100 : null

  const notionalGap =
    s.notional != null && notionalFromQtyAvg != null ? s.notional - notionalFromQtyAvg : null
  const equityGap =
    s.equity != null && s.margin != null && s.realizedPnl != null && s.unrealizedPnl != null
      ? s.equity - (s.margin + s.realizedPnl + s.unrealizedPnl)
      : null
  const roiGap =
    s.totalPnlPercent != null && roiOnMargin != null ? s.totalPnlPercent - roiOnMargin : null
  const hasDrift = [notionalGap, equityGap, roiGap].some(
    (gap) => gap != null && Math.abs(gap) > DRIFT_EPSILON
  )

  return {
    purePricePnl,
    notionalFromQtyAvg,
    notionalFromQtyMark,
    netPnl,
    roiOnMargin,
    roiOnNotional,
    marginRate,
    consistency: { notionalGap, equityGap, impliedFees, roiGap, hasDrift },
  }
}

/* ── 止盈计划：目标价 / 移动止盈回撤，全部由真实配置 + 快照均价派生 ── */

export interface TakeProfitPlan {
  /** static=单一目标价；moving=档位止盈；none=配置里没有止盈参数 */
  mode: 'static' | 'moving' | 'none'
  /** 止盈触发价；未持仓、无均价或无配置时为 null（渲染「—」） */
  target: number | null
  /** 移动止盈首档回撤比例（0~1）；静态/none 为 null */
  drawback: number | null
  /** 生效的档位比例（0~1） */
  ratio: number | null
  /** 目标价到标记价的距离百分比，缺价或缺目标价时为 null */
  distancePct: number | null
  /** 「均价上方/下方 x%」一句方向说明，用于卡片备注 */
  basis: string | null
  /** 长句版备注（均价上方 x%（移动首档）），行内提示用 */
  basisFull: string | null
}

/**
 * 止盈口径（与 RuntimePanel 同源，避免两处各算一套）：
 * - 静态止盈：目标价 = 均价 ×(1 ± take_profit_ratio)，做空在均价下方；
 * - 移动止盈：取**最先触发**的首档比例算目标价；档位 drawback 是触发后的
 *   回撤平仓条件，不是目标价，两者拆成「止盈位置 / 移动止盈回撤」两张卡；
 * - take_profit_ratio 缺失时用档位比例；档位回撤缺失时回落 profit_callback；
 * - 未持仓（无真实均价）一律不编目标价，返回 null 由展示层渲染「—」。
 */
export function deriveTakeProfitPlan(input: {
  side: 'long' | 'short' | null
  avgPrice: number | null
  markPrice: number | null
  inPosition: boolean | null
  tpMode?: string | null
  takeProfitRatio?: number | null
  profitCallback?: number | null
  tiers?: ReadonlyArray<{ ratio: number; drawback?: number }> | null
}): TakeProfitPlan {
  const mode0 = (input.tpMode ?? '').toLowerCase()
  const tiers = input.tiers ?? []
  const first = tiers.length > 0 ? tiers.reduce((a, b) => (a.ratio <= b.ratio ? a : b)) : null
  const moving = mode0 === 'moving' && (first != null || (input.profitCallback ?? 0) > 0)
  const staticRatio =
    input.takeProfitRatio != null && input.takeProfitRatio > 0 ? input.takeProfitRatio : null
  const mode: TakeProfitPlan['mode'] = moving ? 'moving' : staticRatio != null ? 'static' : 'none'
  const ratio = moving ? (first?.ratio ?? staticRatio) : staticRatio

  const avg = input.avgPrice
  const canPrice = avg != null && avg > 0 && ratio != null && ratio > 0
  const target =
    canPrice && input.inPosition !== false
      ? avg * (noteSideSign(input.side) > 0 ? 1 + ratio! : 1 - ratio!)
      : null
  const drawback =
    mode === 'moving' ? (first?.drawback ?? (input.profitCallback ?? null)) : null

  const basis =
    canPrice && ratio != null
      ? `${noteSideSign(input.side) > 0 ? '上方' : '下方'} ${(ratio * 100).toFixed(1)}%`
      : null
  /** 长句版（带「均价」前缀），给运行面板的行内提示用；卡片备注用短版避免挤掉数值。 */
  const basisFull =
    canPrice && ratio != null
      ? `均价${noteSideSign(input.side) > 0 ? '上方' : '下方'} ${(ratio * 100).toFixed(1)}%${
          mode === 'moving' ? '（移动首档）' : ''
        }`
      : null

  const distancePct =
    target != null && input.markPrice != null && input.markPrice > 0
      ? (Math.abs(target - input.markPrice) / input.markPrice) * 100
      : null

  return { mode, target, drawback, ratio, distancePct, basis, basisFull }
}

/** 多头为正、空头为负；方向未知按多头。 */
function noteSideSign(side: 'long' | 'short' | null): number {
  return side === 'short' ? -1 : 1
}

/** 时长格式：秒/分/小时/天，用于「在仓时长」每秒刷新。 */
export function fmtDuration(ms: number): string {
  if (!Number.isFinite(ms) || ms < 0) return DASH
  const totalSec = Math.floor(ms / 1000)
  const mins = Math.floor(totalSec / 60)
  if (mins < 1) return `${totalSec} 秒`
  if (mins < 60) return `${mins} 分 ${totalSec % 60} 秒`
  const hours = Math.floor(mins / 60)
  if (hours < 24) return `${hours} 小时 ${mins % 60} 分`
  const days = Math.floor(hours / 24)
  return `${days} 天 ${hours % 24} 小时`
}

/* ── 统一格式化：所有卡片共用同一套精度，杜绝各组件自行 toFixed ── */

export const DASH = '—'

function fixed(v: number, digits: number): string {
  return v.toLocaleString('en-US', {
    minimumFractionDigits: digits,
    maximumFractionDigits: digits,
  })
}

/** 金额恒 2 位；null 显示「—」。 */
export function fmtMoney(v: number | null): string {
  return v == null ? DASH : `$${fixed(v, 2)}`
}

/**
 * 盈亏：0 显示 $0.00（有效账本值），不再像旧 fmtPnl(0) 那样伪装成「-」；
 * 小额 <0.01 用 4 位，其余 2 位，不再出现 -$0.912210 这种 6 位小数。
 */
export function fmtPnl(v: number | null): string {
  if (v == null) return DASH
  if (v === 0) return '$0.00'
  const digits = Math.abs(v) < 0.01 ? 4 : 2
  return `${v > 0 ? '+' : '-'}$${fixed(Math.abs(v), digits)}`
}

/** 价格：≥1 用 2 位，<1 用 4 位（避免小币种被截断成 0.00）。 */
export function fmtPrice(v: number | null): string {
  if (v == null) return DASH
  return fixed(v, Math.abs(v) < 1 ? 4 : 2)
}

/** 数量：最多 6 位并去掉尾零。 */
export function fmtQty(v: number | null): string {
  if (v == null) return DASH
  return v.toLocaleString('en-US', { maximumFractionDigits: 6 })
}

export function fmtPct(v: number | null, signed = false): string {
  if (v == null) return DASH
  return `${signed && v > 0 ? '+' : ''}${fixed(v, 2)}%`
}

/** 勾稽差额用带符号金额，便于看出方向。 */
export function fmtGap(v: number | null): string {
  if (v == null) return DASH
  if (v === 0) return '$0.00'
  return `${v > 0 ? '+' : '-'}$${fixed(Math.abs(v), 2)}`
}

export function pnlTone(v: number | null): string {
  if (v == null || v === 0) return 'text-foreground'
  return v > 0 ? 'text-quant-green' : 'text-quant-red'
}

export function describePriceSource(source: PositionSnapshot['priceSource']): string {
  switch (source) {
    case 'ws':
      return 'WS 实时'
    case 'kline':
      return 'K 线收盘'
    case 'rest':
      return 'REST 兜底'
    default:
      return '未上报'
  }
}

/** 把真实算出的勾稽差额翻译成人话；不产生任何估算数值。 */
export function describeConsistency(c: PositionConsistency): string[] {
  const notes: string[] = []
  if (c.equityGap == null) {
    notes.push('已实现盈亏未上报，权益无法勾稽')
  } else if (Math.abs(c.equityGap) > DRIFT_EPSILON) {
    notes.push(`权益与账本差额 ${fmtGap(c.equityGap)}`)
  }
  if (c.notionalGap != null && Math.abs(c.notionalGap) > DRIFT_EPSILON) {
    notes.push(`名义仓位差额 ${fmtGap(c.notionalGap)}（数量与均价时点不同步）`)
  }
  if (c.impliedFees != null && Math.abs(c.impliedFees) > DRIFT_EPSILON) {
    notes.push(`浮亏内隐含费用 ${fmtPnl(c.impliedFees)}（后端把开仓手续费摊入浮亏）`)
  }
  if (c.roiGap != null && Math.abs(c.roiGap) > DRIFT_EPSILON) {
    notes.push(`上报收益率与权益口径差 ${fmtPct(c.roiGap, true)}`)
  }
  return notes
}
