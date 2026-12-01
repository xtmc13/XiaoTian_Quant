/**
 * 开仓指标选择器（IndicatorPicker）的指标定义与 config 键映射。
 *
 * 新旧键兼容设计：
 * - 引擎已认识的键（open_macd_enabled/open_macd_period/open_trend_ema_enabled/
 *   open_trend_ema_period/open_bollinger_enabled/open_bollinger_period）按
 *   "选择器派生优先、旧字段回退"写入，引擎以默认参数跑 MACD/EMA/布林带门槛
 *   （布林带门槛为 2026-10-09 引擎新增，键口径与既有 MACD/EMA 一致）；
 * - 新参数统一放 config.indicator_params[<key>]，后端 CRA 解析读新键、回退旧键；
 * - open_indicator 为选择器标记键：rsi/range/trend/custom 的引擎门槛以它路由
 *   （rsi=超卖反弹、range=RSI 中性区、trend=收盘价 vs 均线，custom 走指标沙箱）。
 */

export type OpenIndicatorKey =
  | 'none'
  | 'macd'
  | 'ema_cross'
  | 'trend_ema'
  | 'ema_counter'
  | 'rsi'
  | 'bollinger'
  | 'trend'
  | 'range'
  | 'custom'

export type IndicatorParamValue = number | string

export interface IndicatorFieldDef {
  key: string
  label: string
  type: 'int' | 'float' | 'select'
  default: IndicatorParamValue
  min?: number
  max?: number
  options?: { value: string; label: string }[]
}

export interface IndicatorDef {
  key: Exclude<OpenIndicatorKey, 'none'>
  label: string
  desc: string
  fields: IndicatorFieldDef[]
}

// 币富 K 线周期档位：close=跟随策略工作周期（在主周期 bar 上评估指标），其余对齐币富 5m~8h。
export const PERIOD_OPTIONS = [
  { value: 'close', label: '跟随主周期' },
  { value: '5m', label: '5 分钟' },
  { value: '15m', label: '15 分钟' },
  { value: '30m', label: '30 分钟' },
  { value: '1h', label: '1 小时' },
  { value: '4h', label: '4 小时' },
  { value: '8h', label: '8 小时' },
]

export const OPEN_INDICATORS: IndicatorDef[] = [
  {
    key: 'macd',
    label: 'MACD',
    desc: '快慢线金叉开仓',
    fields: [
      { key: 'fast', label: '快线周期', type: 'int', default: 12, min: 1, max: 500 },
      { key: 'slow', label: '慢线周期', type: 'int', default: 26, min: 1, max: 500 },
      { key: 'signal', label: '信号周期', type: 'int', default: 9, min: 1, max: 200 },
      { key: 'period', label: '监测周期', type: 'select', default: 'close', options: PERIOD_OPTIONS },
    ],
  },
  {
    key: 'ema_cross',
    label: 'EMA交叉',
    desc: '双均线金叉/死叉',
    fields: [
      { key: 'fast', label: '快线周期', type: 'int', default: 12, min: 1, max: 500 },
      { key: 'slow', label: '慢线周期', type: 'int', default: 26, min: 1, max: 500 },
      { key: 'period', label: '监测周期', type: 'select', default: 'close', options: PERIOD_OPTIONS },
    ],
  },
  {
    key: 'ema_counter',
    label: 'EMA交叉（逆势）',
    desc: '逆势反转确认：价格偏离慢线后反转回归时开仓（与顺势 EMA交叉 互为镜像）',
    fields: [
      { key: 'fast', label: '快线周期', type: 'int', default: 12, min: 1, max: 500 },
      { key: 'slow', label: '慢线周期', type: 'int', default: 26, min: 1, max: 500 },
      { key: 'period', label: '监测周期', type: 'select', default: 'close', options: PERIOD_OPTIONS },
    ],
  },
  {
    key: 'rsi',
    label: 'RSI超卖',
    desc: 'RSI 跌破超卖线后重新站上时开仓（超卖反弹确认）',
    fields: [
      { key: 'period', label: 'RSI 周期', type: 'int', default: 14, min: 2, max: 200 },
      { key: 'oversold', label: '超卖阈值', type: 'int', default: 30, min: 1, max: 100 },
      { key: 'overbought', label: '超买阈值', type: 'int', default: 70, min: 1, max: 100 },
    ],
  },
  {
    key: 'bollinger',
    label: '布林带',
    desc: '跌破下轨收回或下轨向上拐点开仓',
    fields: [
      // period 被布林周期占用（数值型），监测周期键用 timeframe（引擎回退同源）。
      { key: 'period', label: '布林周期', type: 'int', default: 20, min: 2, max: 500 },
      { key: 'std', label: '标准差倍数', type: 'float', default: 2, min: 0.5, max: 10 },
      { key: 'timeframe', label: '监测周期', type: 'select', default: 'close', options: PERIOD_OPTIONS },
    ],
  },
  {
    key: 'trend',
    label: '趋势确认',
    desc: '收盘价站上均线确认趋势后开仓（做空方向为跌破均线）',
    fields: [
      { key: 'period', label: '均线周期', type: 'int', default: 20, min: 2, max: 500 },
      {
        key: 'ma_type',
        label: '均线类型',
        type: 'select',
        default: 'EMA',
        options: [
          { value: 'EMA', label: 'EMA（指数移动平均）' },
          { value: 'SMA', label: 'SMA（简单移动平均）' },
        ],
      },
    ],
  },
  {
    key: 'range',
    label: '震荡',
    desc: 'RSI 处于中性区（50±带宽）时开仓，避开超买超卖极端行情',
    fields: [
      { key: 'period', label: 'RSI 周期', type: 'int', default: 14, min: 2, max: 200 },
      { key: 'neutral_band', label: '中性带宽（±）', type: 'int', default: 10, min: 1, max: 50 },
    ],
  },
  {
    key: 'custom',
    label: '自定义指标',
    desc: '使用指标实验室的自定义指标开仓',
    fields: [],
  },
]

export function getIndicatorDef(key: OpenIndicatorKey): IndicatorDef | undefined {
  return OPEN_INDICATORS.find((d) => d.key === key)
}

export function defaultIndicatorParams(key: OpenIndicatorKey): Record<string, IndicatorParamValue> {
  const def = getIndicatorDef(key)
  if (!def) return {}
  return Object.fromEntries(def.fields.map((f) => [f.key, f.default]))
}

/**
 * 数值校验（宽松）：fast<slow 只给提示不硬拦；范围/正整数违规返回错误文案，
 * 由调用方决定提示或拦截。
 */
export function validateIndicatorValues(
  key: OpenIndicatorKey,
  values: Record<string, IndicatorParamValue>
): string | null {
  const def = getIndicatorDef(key)
  if (!def) return null
  for (const f of def.fields) {
    const v = values[f.key]
    if (v == null || v === '') continue
    if (f.type === 'select') continue
    const n = Number(v)
    if (!Number.isFinite(n)) return `${f.label}必须是数字`
    if (f.type === 'int' && !Number.isInteger(n)) return `${f.label}必须是正整数`
    if (f.min != null && n < f.min) return `${f.label}不能小于 ${f.min}`
    if (f.max != null && n > f.max) return `${f.label}不能大于 ${f.max}`
  }
  const fast = Number(values.fast)
  const slow = Number(values.slow)
  if (Number.isFinite(fast) && Number.isFinite(slow) && fast >= slow) {
    return '提示：快线周期建议小于慢线周期（当前 fast ≥ slow）'
  }
  return null
}

/** 选择器值 → 引擎兼容键 + 新键（写入 config 的对象片段）。 */
export interface OpenIndicatorConfig {
  open_macd_enabled: boolean
  open_macd_period: string
  open_counter_ema_enabled: boolean
  open_counter_ema_period: string
  open_trend_ema_enabled: boolean
  open_trend_ema_period: string
  open_bollinger_enabled: boolean
  open_bollinger_period: string
  open_indicator?: string
  indicator_params?: Record<string, unknown>
}

export function buildOpenIndicatorConfig(
  key: OpenIndicatorKey,
  params: Record<string, IndicatorParamValue>,
  custom: { code_id: number; name: string } | null
): OpenIndicatorConfig {
  const cfg: OpenIndicatorConfig = {
    open_macd_enabled: false,
    open_macd_period: 'close',
    open_counter_ema_enabled: false,
    open_counter_ema_period: 'close',
    open_trend_ema_enabled: false,
    open_trend_ema_period: 'close',
    open_bollinger_enabled: false,
    open_bollinger_period: 'close',
  }
  if (key === 'none') return cfg
  cfg.open_indicator = key
  const period = typeof params.period === 'string' && params.period !== 'close' ? params.period : undefined
  switch (key) {
    case 'macd':
      cfg.open_macd_enabled = true
      cfg.open_macd_period = period ?? 'close'
      cfg.indicator_params = { macd: { ...params } }
      break
    case 'ema_cross':
      // 引擎侧以"顺势 EMA"门槛承载双均线类指标。
      cfg.open_trend_ema_enabled = true
      cfg.open_trend_ema_period = period ?? 'close'
      cfg.indicator_params = { ema_cross: { ...params } }
      break
    case 'trend_ema':
      // 趋势方向闸门（引擎 openIndicatorsConfirmed 中排在最前）。
      cfg.open_trend_ema_enabled = true
      cfg.open_trend_ema_period = period ?? 'close'
      cfg.indicator_params = { trend_ema: { ...params } }
      break
    case 'ema_counter':
      // 引擎侧以"逆势 EMA"门槛承载（反转确认，open_counter_ema_* 键）。
      // open_indicator 标记键一并写入 'ema_counter'：引擎 openIndicatorsConfirmed
      // 的 open_indicator 分支不消费该值，回落到 enabled 键判定（逆势门槛）。
      cfg.open_counter_ema_enabled = true
      cfg.open_counter_ema_period = period ?? 'close'
      cfg.indicator_params = { ema_counter: { ...params } }
      break
    case 'bollinger': {
      // 布林带的监测周期键是 timeframe（period 被布林周期占用为数值型）。
      const tf = typeof params.timeframe === 'string' && params.timeframe !== 'close' ? params.timeframe : undefined
      cfg.open_bollinger_enabled = true
      cfg.open_bollinger_period = tf ?? 'close'
      cfg.indicator_params = { bollinger: { ...params } }
      break
    }
    case 'trend':
      // 引擎经 open_indicator='trend' 路由到趋势门槛（收盘价 vs MA(period)，
      // ma_type 支持 EMA/SMA）；open_trend_ema_enabled 旧键仅作存量回退兼容。
      cfg.open_trend_ema_enabled = true
      cfg.open_trend_ema_period = 'close'
      cfg.indicator_params = { trend: { ...params } }
      break
    case 'rsi':
    case 'range':
      // 引擎读 open_indicator + indicator_params 执行真实门槛（rsi=超卖反弹、
      // range=RSI 中性区，cra openIndicatorsConfirmed 的 H2 分支）。
      cfg.indicator_params = { [key]: { ...params } }
      break
    case 'custom':
      cfg.indicator_params = { custom: custom ?? {} }
      break
  }
  return cfg
}

/** 从旧 config（snake_case payload）反推选择器状态（编辑回显用）。 */
export function detectOpenIndicator(payload: Record<string, unknown>): {
  indicator: OpenIndicatorKey
  params: Record<string, IndicatorParamValue>
  custom: { code_id: number; name: string } | null
  /** 存量顺势多/空记录的方向提示（记录未存 direction 时回填用）。 */
  directionHint?: 'long' | 'short'
} {
  const indicatorParams = (payload.indicator_params as Record<string, unknown> | undefined) ?? {}
  const openIndicator = (payload.open_indicator as string) || ''
  if (openIndicator) {
    // 存量记录：顺势多/顺势空已下线，回退显示为 EMA交叉（方向沿记录原值）。
    if (openIndicator === 'trend_long' || openIndicator === 'trend_short') {
      const params = (indicatorParams[openIndicator] as Record<string, IndicatorParamValue> | undefined) ?? {}
      return {
        indicator: 'ema_cross',
        params: { ...defaultIndicatorParams('ema_cross'), ...params },
        custom: null,
        directionHint: openIndicator === 'trend_long' ? 'long' : 'short',
      }
    }
    const params = (indicatorParams[openIndicator] as Record<string, IndicatorParamValue> | undefined) ?? {}
    const custom =
      openIndicator === 'custom'
        ? (indicatorParams.custom as { code_id: number; name: string } | undefined) ?? null
        : null
    return {
      indicator: openIndicator as OpenIndicatorKey,
      params: { ...defaultIndicatorParams(openIndicator as OpenIndicatorKey), ...params },
      custom,
    }
  }
  // 回退：按旧 enabled 键推导
  if (payload.open_macd_enabled === true) {
    return { indicator: 'macd', params: defaultIndicatorParams('macd'), custom: null }
  }
  if (payload.open_bollinger_enabled === true) {
    const sub = ((payload.indicator_params as Record<string, unknown> | undefined)?.bollinger ??
      {}) as Record<string, IndicatorParamValue>
    return { indicator: 'bollinger', params: { ...defaultIndicatorParams('bollinger'), ...sub }, custom: null }
  }
  if (payload.open_trend_ema_enabled === true) {
    // 趋势判定已是独立区块（表单①），不再作为开仓指标卡出现；这里只回显既有 trend 记录。
    return { indicator: 'trend', params: defaultIndicatorParams('trend'), custom: null }
  }
  if (payload.open_counter_ema_enabled === true) {
    // L16：counter 语义必须保持——此前回退显示为 ema_cross，再保存经
    // buildOpenIndicatorConfig 写成 open_trend_ema_enabled，逆势门槛被静默
    // 改成顺势。独立的 ema_counter 键让"显示→再保存"闭环不改变语义。
    const params =
      (indicatorParams['ema_counter'] as Record<string, IndicatorParamValue> | undefined) ?? {}
    return { indicator: 'ema_counter', params: { ...defaultIndicatorParams('ema_counter'), ...params }, custom: null }
  }
  return { indicator: 'none', params: {}, custom: null }
}
