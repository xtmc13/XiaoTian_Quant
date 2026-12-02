import type { AddPositionItem, MovingTPTier } from '@/types'
import { apiPayloadToCraParams } from '@/components/strategy/CRAParamForm'
import type { CRAParams } from '@/components/strategy/CRAParamForm'
import { PERCENTAGE_FIELD_THRESHOLDS } from './craPercentUtils'

export type StrategyMultiplierPreset =
  | 'martin'
  | 'wallstreet'
  | 'aggressive'
  | 'conservative'
  | 'high_frequency'
  | 'contract_martin'

const MAX_ORDER_COUNT = 20

/**
 * CRA 实拍默认补仓差价序列。
 * 现货 7 笔：3.5, 5, 7, 9, 11, 13, 15
 * 合约 9 笔：3, 4, 5, 7, 9, 10, 11, 12, 15
 */
const DEFAULT_SPREAD_SEQUENCES: Record<StrategyMultiplierPreset, number[]> = {
  martin: [3.5, 5, 7, 9, 11, 13, 15],
  wallstreet: [3.5, 5, 7, 9, 11, 13, 15],
  aggressive: [3.5, 5, 7, 9, 11, 13, 15],
  conservative: [3.5, 5, 7, 9, 11, 13, 15],
  high_frequency: [3.5, 5, 7, 9, 11, 13, 15],
  contract_martin: [3, 4, 5, 7, 9, 10, 11, 12, 15],
}

/**
 * Default market-specific CRA parameters.
 * These values must stay aligned with the CRA product specification.
 */
export interface MarketDefaults {
  firstOrderAmount: number
  orderCount: number
  loopCount: number
  stopLossRatio: number
  leverage: number
  addPositions: (preset: StrategyMultiplierPreset) => AddPositionItem[]
}

export const MARKET_DEFAULTS: Record<'spot' | 'contract', MarketDefaults> = {
  spot: {
    firstOrderAmount: 10,
    orderCount: 7,
    loopCount: 100,
    stopLossRatio: 0,
    leverage: 1,
    addPositions: (preset) => createDefaultAddPositions(preset, 7),
  },
  contract: {
    firstOrderAmount: 5,
    orderCount: 9,
    loopCount: 5000,
    stopLossRatio: 40,
    leverage: 10,
    addPositions: (preset) => createDefaultAddPositions(preset, 9),
  },
}

/**
 * Return the raw multiplier sequence for a given strategy preset.
 * - martin / aggressive / conservative / high_frequency: powers of two, first order = 1.
 * - wallstreet: Fibonacci-style sequence 1,2,3,5,8,13,21,34,55...
 * - contract_martin: variant martingale used for contract strategies,
 *   where each multiplier repeats once before doubling (1,2,4,4,8,8,16,16,32...).
 */
export function getMultiplierSequence(preset: StrategyMultiplierPreset): number[] {
  if (preset === 'wallstreet') {
    const seq: number[] = [1, 2]
    while (seq.length < MAX_ORDER_COUNT) {
      seq.push(seq[seq.length - 1] + seq[seq.length - 2])
    }
    return seq
  }
  if (preset === 'contract_martin') {
    const seq: number[] = [1, 2]
    let current = 4
    while (seq.length < MAX_ORDER_COUNT) {
      seq.push(current)
      seq.push(current)
      current *= 2
    }
    return seq
  }
  // martin and all spot variants default to powers of two with first order = 1x
  return Array.from({ length: MAX_ORDER_COUNT }, (_, i) => Math.pow(2, i))
}

/**
 * Build a default per-order add-position table.
 * When baseSpread is omitted, uses the CRA实拍 sequences above.
 * When baseSpread is provided, falls back to an arithmetic 1.5% step sequence.
 */
export function createDefaultAddPositions(
  preset: StrategyMultiplierPreset,
  orderCount: number,
  baseSpread?: number,
  baseCallback = 0.3
): AddPositionItem[] {
  const count = Math.min(Math.max(1, orderCount), MAX_ORDER_COUNT)
  const multipliers = getMultiplierSequence(preset)
  const spreadSeq = baseSpread == null ? DEFAULT_SPREAD_SEQUENCES[preset] : undefined
  return Array.from({ length: count }, (_, i) => {
    const order = i + 1
    const spread = spreadSeq?.[i] ?? Number(((baseSpread ?? 3.5) + i * 1.5).toFixed(1))
    return {
      order,
      multiplier: multipliers[i] ?? 1,
      spread,
      callback: i === 0 ? baseCallback : 0.5,
      emaEnabled: false,
    }
  })
}

/**
 * Default 4-tier moving take-profit tiers.
 */
export function createDefaultMovingTPTiers(market: 'spot' | 'contract'): MovingTPTier[] {
  if (market === 'contract') {
    return [
      { ratio: 1.1, drawback: 15 },
      { ratio: 2, drawback: 10 },
      { ratio: 3, drawback: 10 },
      { ratio: 4, drawback: 10 },
    ]
  }
  return [
    { ratio: 2, drawback: 20 },
    { ratio: 3, drawback: 20 },
    { ratio: 4, drawback: 10 },
    { ratio: 5, drawback: 10 },
  ]
}

/**
 * Calculate total capital required for the add-position plan.
 * Includes the first order (after its multiplier) plus every consumable
 * add-position tier. 引擎口径（2026-10-10 H3）：order=N 对应第 N 次补仓、
 * order_count=补仓次数，只有 1≤order≤orderCount 的档会被消费——超出
 * 补仓次数的配置行永不下单，不计入总额。
 */
export function calculateAddPositionTotal(
  firstOrderAmount: number,
  firstOrderMultiplier: number,
  addPositions: AddPositionItem[],
  orderCount: number
): number {
  const first = firstOrderAmount * firstOrderMultiplier
  return addPositions
    .filter((pos) => pos.order >= 1 && pos.order <= orderCount)
    .reduce((sum, pos) => sum + first * pos.multiplier, first)
}

/**
 * Map a strategy_type value to a multiplier preset.
 */
export function strategyTypeToMultiplierPreset(
  strategyType: string,
  market: 'spot' | 'contract'
): StrategyMultiplierPreset {
  if (strategyType === 'wallstreet') return 'wallstreet'
  if (strategyType === 'martin_trend' || strategyType === 'martin') return 'martin'
  if (strategyType === 'aggressive') return 'aggressive'
  if (strategyType === 'conservative') return 'conservative'
  if (strategyType === 'high_frequency' || strategyType === 'high_flat') return 'high_frequency'
  // contract trend/counter types use the variant martingale sequence
  if (market === 'contract') return 'contract_martin'
  return 'martin'
}

/**
 * 接受 CRA 参数包的策略类型（P0-4 防呆集合）：cra_contract/cra_spot 及后端
 * 启动时映射到 CRA 引擎的全部前端别名（handler mapCRAFactory）。集合外类型
 * （macd/rsi/trend/ScriptStrategy 等纯指标或脚本策略）不得携带补仓/移动止盈
 * 参数——运行时会被参数注册表静默丢弃，保存即"残废配置"。
 */
export const CRA_COMPATIBLE_TYPES: ReadonlySet<string> = new Set([
  'cra_contract',
  'cra_spot',
  // mapCRAFactory spotTypes
  'martin_trend',
  'wallstreet',
  'aggressive',
  'conservative',
  'high_frequency',
  // mapCRAFactory contractTypes
  'trend_long',
  'trend_short',
  'counter_stable',
  'counter_safe',
  'head_tail_arbitrage',
  // 支撑回踩反弹：信号态自制（支撑位/暴跌/回踩），仓位管理复用 CRA 补仓/移动止盈
  'support_rebound',
  // 流动性热力扫反：信号态自制（流动性池/扫反包），仓位管理复用 CRA（池触发补仓）
  'liquidity_heat',
])

export function isCRAStrategyType(strategyType: string): boolean {
  return CRA_COMPATIBLE_TYPES.has(strategyType)
}

/** CRA 特征键：config 中含任一即视为 CRA 参数包（与后端 craFormMarkers 对齐）。 */
export const CRA_FEATURE_KEYS: readonly string[] = [
  'first_order_amount',
  'first_order_multiplier',
  'add_positions',
  'tp_mode',
  'take_profit_method',
  'moving_take_profit_tiers',
  'enable_add_position',
]

/** 从 config 对象剥离 CRA 专属键（非 CRA 类型保存时调用，防止残废配置）。 */
export function stripCRAFeatureKeys(config: Record<string, unknown>): Record<string, unknown> {
  const out: Record<string, unknown> = {}
  for (const [k, v] of Object.entries(config)) {
    if (!(CRA_FEATURE_KEYS as readonly string[]).includes(k)) out[k] = v
  }
  return out
}

/**
 * Create default CRA params for a given market.
 */
export function createDefaultCRAParams(market: 'spot' | 'contract'): CRAParams {
  const defaults = MARKET_DEFAULTS[market]
  const preset = market === 'contract' ? 'contract_martin' : 'martin'
  return {
    firstOrderPrice: 0,
    entryPullbackEnabled: false,
    entryPullbackRatio: 50,
    entryPullbackTimeoutMin: 15,
    firstOrderAmount: defaults.firstOrderAmount,
    firstOrderMultiplier: 1,
    tradeCountMode: 'cycle',
    loopCount: defaults.loopCount,
    enableAddPosition: true,
    orderCount: defaults.orderCount,
    addPositions: defaults.addPositions(preset),
    tpMethod: 'full',
    tpMode: 'static',
    tpRatio: 1.3,
    profitCallback: 0.1,
    movingTPTiers: createDefaultMovingTPTiers(market),
    openMacdEnabled: false,
    openMacdPeriod: 'close',
    openCounterEmaEnabled: false,
    openCounterEmaPeriod: '15m',
    openTrendEmaEnabled: false,
    openTrendEmaPeriod: '15m',
    trendEmaFast: 12,
    trendEmaSlow: 26,
    openMacdTrigger: 'cross_close',
    openBreakoutLookback: 3,
    openTrendGateMode: 'strict',
    openBollingerEnabled: false,
    openBollingerPeriod: 'close',
    openIndicator: 'none',
    openIndicatorParams: {},
    openIndicatorCustom: null,
    addMacdEnabled: false,
    addMacdPeriod: 'close',
    addEmaEnabled: false,
    addEmaPeriod: 'close',
    waterfallEnabled: true,
    waterfall: 2,
    stopLossEnabled: market === 'contract',
    stopLossType: 'ratio',
    stopLossRatio: defaults.stopLossRatio,
    stopLossAmount: 0,
    stopLossPrice: 0,
    reverseTP: 'close',
    reverseSL: false,
    burnGlobalEnabled: false,
    burnGlobalThreshold: 5,
    burnGlobalCloseRatio: 50,
    burnDualEnabled: false,
    burnDualThreshold: 3,
    openDouble: false,
    followTrend: false,
    leverage: defaults.leverage,
    direction: 'long',
  }
}

/* ─── Legacy config migration ───────────────────────────────────────── */

/**
 * Migrate legacy config_json / localStorage / template data into the current
 * CRAParams shape. Unknown/deprecated fields are ignored.
 */
export function migrateLegacyConfigToCRAParams(
  parsed: Record<string, unknown> | null | undefined,
  market: 'spot' | 'contract'
): CRAParams {
  const base = createDefaultCRAParams(market)
  if (!parsed || typeof parsed !== 'object') return base

  // Convert known backend decimal fields to UI percentages and map snake_case keys.
  const migrated = apiPayloadToCraParams(parsed as Partial<Parameters<typeof apiPayloadToCraParams>[0]>)

  // Determine multiplier preset from strategy_type if present
  const strategyTypeHint = typeof parsed.strategy_type === 'string' ? parsed.strategy_type : undefined
  const multiplierPreset = strategyTypeToMultiplierPreset(strategyTypeHint ?? '', market)

  // Reconcile addPositions: use correct multipliers for the strategy type,
  // but preserve spread/callback/ema from the migrated data.
  let addPositions = migrated.addPositions
  if (Array.isArray(parsed.add_positions)) {
    const defaults = createDefaultAddPositions(multiplierPreset, migrated.orderCount)
    addPositions = defaults.map((defaultRow, index) => {
      const migratedRow = migrated.addPositions[index]
      return {
        ...defaultRow,
        spread: migratedRow?.spread ?? defaultRow.spread,
        callback: migratedRow?.callback ?? defaultRow.callback,
        emaEnabled: migratedRow?.emaEnabled ?? defaultRow.emaEnabled,
      }
    })
  }

  return {
    ...migrated,
    addPositions,
  }
}

/* ── 服务端默认参数兜底（GET /strategies/defaults + /strategies/contract-defaults）── */

/** 服务端 defaults 响应的最小结构（与 lib/api StrategyDefaultsResponse 同构，避免运行时依赖）。 */
export interface ServerStrategyDefaults {
  strategies?: { key: string; parameters?: Record<string, unknown> }[]
  contract_defaults?: {
    leverage?: number
    direction?: string
    margin_mode?: string
    max_positions?: number
    maintenance_margin_rate?: number
  } | null
}

/** 前端现货类型 → 服务端 defaults key（服务端只有 martin/wallstreet 两档案）。 */
const SERVER_DEFAULT_KEY: Record<string, string> = {
  martin_trend: 'martin_trend_v2',
  wallstreet: 'wallstreet_v2',
}

function numOr(v: unknown): number | undefined {
  const n = typeof v === 'string' ? parseFloat(v) : (v as number)
  return typeof n === 'number' && isFinite(n) ? n : undefined
}

/**
 * 把服务端默认参数叠加到表单 CRAParams（创建场景一次性兜底；失败时保持本地默认）。
 * 口径换算：服务端小数为分数（0.013 = 1.3%），表单 UI 为百分数（1.3）。
 * - 现货档案类型（martin_trend/wallstreet）：首单金额/止盈/回调/防瀑布/首单双倍/
 *   补仓差价与回调（按现有 ladder 档数等差重算 spread，multiplier 不动）。
 * - 合约：杠杆与方向（both→dual）。
 */
export function applyServerStrategyDefaults(
  base: CRAParams,
  args: { market: 'spot' | 'contract'; strategyType: string; defaults?: ServerStrategyDefaults | null }
): CRAParams {
  const { market, strategyType, defaults } = args
  if (!defaults) return base

  if (market === 'contract') {
    const cd = defaults.contract_defaults
    if (!cd) return base
    const next = { ...base }
    const leverage = numOr(cd.leverage)
    if (leverage && leverage > 0) next.leverage = leverage
    if (cd.direction === 'both') next.direction = 'dual'
    else if (cd.direction === 'long' || cd.direction === 'short') next.direction = cd.direction
    return next
  }

  const key = SERVER_DEFAULT_KEY[strategyType] ?? strategyType
  const entry = (defaults.strategies ?? []).find((s) => s.key === key)
  const p = entry?.parameters
  if (!p) return base

  const next = { ...base }
  const firstOrderAmount = numOr(p.first_order_amount)
  if (firstOrderAmount && firstOrderAmount > 0) next.firstOrderAmount = firstOrderAmount
  const tpRatio = numOr(p.take_profit_ratio)
  if (tpRatio && tpRatio > 0) next.tpRatio = tpRatio * 100
  const profitCallback = numOr(p.profit_callback)
  if (profitCallback && profitCallback > 0) next.profitCallback = profitCallback * 100
  const flashCrash = numOr(p.flash_crash_protection)
  if (flashCrash && flashCrash > 0) {
    next.waterfall = flashCrash * 100
    next.waterfallEnabled = true
  }
  if (p.double_first_order === true) next.firstOrderMultiplier = 2
  const spreadPct = numOr(p.add_position_spread)
  const callbackPct = numOr(p.add_position_callback)
  if ((spreadPct && spreadPct > 0) || (callbackPct && callbackPct > 0)) {
    next.addPositions = base.addPositions.map((row, i) => ({
      ...row,
      // L15：spread 生成钳到换算阈值域内（addPositionSpread 阈值 0.5 ↔ UI 50%）。
      // 超阈值后保存的小数值回填时会被 decimalToPercent 当作"已是百分数"原样
      // 显示（0.525%），再保存静默缩 100 倍——生成器从源头杜绝越阈。生成值
      // 舍入 6 位小数（与保存侧 percentToDecimal 同精度），浮点噪声不进表单。
      spread:
        spreadPct && spreadPct > 0
          ? Math.min(Math.round(spreadPct * 100 * (i + 1) * 1e6) / 1e6, PERCENTAGE_FIELD_THRESHOLDS.addPositionSpread * 100)
          : row.spread,
      callback: callbackPct && callbackPct > 0 ? callbackPct * 100 : row.callback,
    }))
  }
  return next
}
