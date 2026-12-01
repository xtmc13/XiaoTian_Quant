import { useMemo, useState } from 'react'
import { cn } from '@/lib/utils'
import { Settings2, TrendingUp } from 'lucide-react'
import type { AddPositionItem, MovingTPTier } from '@/types'
import { percentToDecimal, decimalToPercent, PERCENTAGE_FIELD_THRESHOLDS } from '@/lib/craPercentUtils'
import { AddPositionModal } from './AddPositionModal'
import { MovingTPModal } from './MovingTPModal'
import { IndicatorPicker } from './IndicatorPicker'
import type { StrategyParamDef } from '@/types'
import {
  buildOpenIndicatorConfig,
  detectOpenIndicator,
  type IndicatorParamValue,
  type OpenIndicatorKey,
} from './indicatorPresets'

export type MarketType = 'spot' | 'contract'

/** 开仓/补仓指标的监测周期档位（币富 5m~8h；close=跟随策略工作周期）。 */
export type CRAIndicatorPeriod = 'close' | '5m' | '15m' | '30m' | '1h' | '4h' | '8h'

export const CRA_INDICATOR_PERIOD_OPTIONS: { value: CRAIndicatorPeriod; label: string }[] = [
  { value: 'close', label: '关闭' },
  { value: '5m', label: '5 分钟' },
  { value: '15m', label: '15 分钟' },
  { value: '30m', label: '30 分钟' },
  { value: '1h', label: '1 小时' },
  { value: '4h', label: '4 小时' },
  { value: '8h', label: '8 小时' },
]

export interface CRAParams {
  // ── 开仓设置 ──
  firstOrderPrice: number
  firstOrderAmount: number
  firstOrderMultiplier: number
  tradeCountMode: 'single' | 'cycle'
  loopCount: number

  // ── 补仓设置 ──
  enableAddPosition: boolean
  orderCount: number
  addPositions: AddPositionItem[]

  // ── 止盈设置 ──
  tpMethod: 'full' | 'tail' | 'head_tail'
  tpMode: 'static' | 'moving'
  tpRatio: number
  profitCallback: number
  movingTPTiers: MovingTPTier[]

  // ── 合约开仓指标 ──
  openMacdEnabled: boolean
  openMacdPeriod: CRAIndicatorPeriod
  openCounterEmaEnabled: boolean
  openCounterEmaPeriod: CRAIndicatorPeriod
  openTrendEmaEnabled: boolean
  openTrendEmaPeriod: CRAIndicatorPeriod
  /** 趋势 EMA 快/慢线（趋势判定区块，排在开仓指标之前） */
  trendEmaFast: number
  trendEmaSlow: number
  /** 进场触发口径：cross_close=等收盘金叉（最迟）/dif_turn=DIF 拐头/trend_breakout=突破前N根高点 */
  openMacdTrigger: 'cross_close' | 'dif_turn' | 'trend_breakout'
  /** trend_breakout 的回看根数（1~20） */
  openBreakoutLookback: number
  /** 趋势闸门强度：strict=EMA 排列+收盘站边（默认）；dif_slope=只看 DIF 斜率（提前量） */
  openTrendGateMode: 'strict' | 'dif_slope' 
  // 布林带开仓门槛（引擎 2026-10-09 新增；默认关闭零行为变化）
  openBollingerEnabled: boolean
  openBollingerPeriod: CRAIndicatorPeriod

  // ── 开仓指标选择器（IndicatorPicker）──
  openIndicator: OpenIndicatorKey
  openIndicatorParams: Record<string, IndicatorParamValue>
  openIndicatorCustom: { code_id: number; name: string } | null

  // ── 合约补仓指标 ──
  addMacdEnabled: boolean
  addMacdPeriod: CRAIndicatorPeriod
  addEmaEnabled: boolean
  addEmaPeriod: CRAIndicatorPeriod

  // ── 风控 ──
  waterfallEnabled: boolean
  waterfall: number

  // ── 合约止损 ──
  stopLossEnabled: boolean
  stopLossType: 'ratio' | 'amount' | 'price'
  stopLossRatio: number
  stopLossAmount: number
  stopLossPrice: number

  // ── 合约反向止盈/止损 ──
  reverseTP: CRAIndicatorPeriod
  reverseSL: boolean

  // ── 合约燃烧 ──
  burnGlobalEnabled: boolean
  burnGlobalThreshold: number
  /** 全局燃烧斩仓比例（UI 百分比 10-90，payload 小数 0.1-0.9，默认 50%）。 */
  burnGlobalCloseRatio: number
  burnDualEnabled: boolean
  burnDualThreshold: number

  // ── 其他 ──
  openDouble: boolean
  followTrend: boolean
  leverage: number
  direction: 'long' | 'short' | 'dual'
}

export const DEFAULT_CRA_PARAMS: CRAParams = {
  firstOrderPrice: 0,
  firstOrderAmount: 10,
  firstOrderMultiplier: 1,
  // L17：默认循环模式对齐后端（ParseCRAParams/DefaultSpot/DefaultContract
  // 三处默认 'cycle'；SpotStrategyForm 与 loopCount 默认 100/5000 也只有
  // 循环语义下才有意义）。此前表单默认 'single' 与后端不一致。
  tradeCountMode: 'cycle',
  loopCount: 100,
  enableAddPosition: true,
  orderCount: 7,
  addPositions: [],
  tpMethod: 'full',
  tpMode: 'static',
  tpRatio: 1.3,
  profitCallback: 0.1,
  movingTPTiers: [
    { ratio: 2, drawback: 20 },
    { ratio: 3, drawback: 20 },
    { ratio: 4, drawback: 10 },
    { ratio: 5, drawback: 10 },
  ],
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
  stopLossEnabled: false,
  stopLossType: 'ratio',
  stopLossRatio: 0,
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
  leverage: 1,
  direction: 'long',
}

/** 为 Settings 页面提供的简化默认参数 */
export const DEFAULT_CRA_SETTINGS: CRAParams = { ...DEFAULT_CRA_PARAMS }

/**
 * 将开仓指标选择写回 CRAParams：选择器派生引擎兼容键（open_macd/open_trend_ema/
 * open_bollinger 等旧字段同步写入）。IndicatorPicker onChange 与创建页
 * ?indicator= 预选（指标策略快捷卡）共用同一条路径，避免口径漂移。
 */
export function withOpenIndicator(
  base: CRAParams,
  sel: { indicator: OpenIndicatorKey; params: Record<string, IndicatorParamValue>; custom: { code_id: number; name: string } | null }
): CRAParams {
  const cfg = buildOpenIndicatorConfig(sel.indicator, sel.params, sel.custom)
  return {
    ...base,
    openIndicator: sel.indicator,
    openIndicatorParams: sel.params,
    openIndicatorCustom: sel.custom,
    openMacdEnabled: cfg.open_macd_enabled,
    openMacdPeriod: cfg.open_macd_period as CRAParams['openMacdPeriod'],
    openCounterEmaEnabled: cfg.open_counter_ema_enabled,
    openCounterEmaPeriod: cfg.open_counter_ema_period as CRAParams['openCounterEmaPeriod'],
    // 趋势判定已独立成区块（①，排在开仓指标之前）：选进场指标不得覆盖它，
    // 只有显式选了「趋势」类指标才顺带打开，避免用户先开趋势、再选指标被静默关掉。
    openTrendEmaEnabled: cfg.open_trend_ema_enabled ? true : base.openTrendEmaEnabled,
    openTrendEmaPeriod: cfg.open_trend_ema_enabled
      ? (cfg.open_trend_ema_period as CRAParams['openTrendEmaPeriod'])
      : base.openTrendEmaPeriod,
    openBollingerEnabled: cfg.open_bollinger_enabled,
    openBollingerPeriod: cfg.open_bollinger_period as CRAParams['openBollingerPeriod'],
  }
}

/* ─── useCRAConfig hook ─────────────────────────────────────────────── */
export function useCRAConfig() {
  const getStored = (): CRAParams | null => {
    try {
      const raw = localStorage.getItem('xt-cra-config')
      return raw ? JSON.parse(raw) : null
    } catch {
      return null
    }
  }

  const setStored = (next: CRAParams) => {
    localStorage.setItem('xt-cra-config', JSON.stringify(next))
  }

  return { getStored, setStored }
}

const inputCls =
  'w-full bg-quant-bg border border-quant-border rounded-lg px-3 py-2 text-xs focus:outline-none focus:border-quant-gold'

interface SectionProps {
  title: string
  children: React.ReactNode
}

function Section({ title, children }: SectionProps) {
  return (
    <div className="rounded-xl border border-quant-border bg-quant-card p-4 space-y-4">
      <div className="text-xs font-semibold text-quant-gold">{title}</div>
      {children}
    </div>
  )
}

interface PeriodSelectProps {
  label: string
  enabled: boolean
  period: CRAIndicatorPeriod
  onToggle: (v: boolean) => void
  onPeriodChange: (v: CRAIndicatorPeriod) => void
}

function PeriodSelect({ label, enabled, period, onToggle, onPeriodChange }: PeriodSelectProps) {
  return (
    <div className="flex items-center gap-3">
      <label className="flex items-center gap-2 text-xs text-muted-foreground cursor-pointer">
        <input type="checkbox" checked={enabled} onChange={(e) => onToggle(e.target.checked)} className="rounded" />
        <span className={enabled ? 'text-foreground' : ''}>{label}</span>
      </label>
      {enabled && (
        <select
          value={period}
          onChange={(e) => onPeriodChange(e.target.value as CRAIndicatorPeriod)}
          className="bg-quant-bg border border-quant-border rounded px-2 py-1 text-xs focus:outline-none focus:border-quant-gold"
        >
          {CRA_INDICATOR_PERIOD_OPTIONS.map((o) => (
            <option key={o.value} value={o.value}>
              {o.label}
            </option>
          ))}
        </select>
      )}
    </div>
  )
}

interface CRAParamFormProps {
  value: CRAParams
  onChange: (next: CRAParams) => void
  market: MarketType
  className?: string
  /** 开仓设置区渲染模式：indicator-only 只保留开仓指标块（现货网格模式的网格参数替代数字字段）。 */
  openFields?: 'full' | 'indicator-only'
  /** 隐藏补仓设置区（现货网格：ladder 由区间/格数自动生成）。 */
  hideAddPosition?: boolean
  /** 已选策略：经三级选项进入的策略类型，其动态参数走与指标一致的弹窗
   *  （点击策略卡/⚙ 打开，确认后整批回写；用户明确"原本是点击这个才弹窗"，
   *  不接受内嵌面板）。 */
  strategyAddon?: {
    label: string
    desc?: string
    paramDefs: StrategyParamDef[]
    loading: boolean
    values: Record<string, unknown>
    onConfirm: (next: Record<string, unknown>) => void
  } | null
}

export function CRAParamForm({ value, onChange, market, className, openFields = 'full', hideAddPosition = false, strategyAddon = null }: CRAParamFormProps) {
  const showOpenFields = openFields === 'full'
  const [showAddPositionModal, setShowAddPositionModal] = useState(false)
  const [showMovingTPModal, setShowMovingTPModal] = useState(false)

  const update = <K extends keyof CRAParams>(key: K, val: CRAParams[K]) => {
    onChange({ ...value, [key]: val })
  }

  const totalAddPosition = useMemo(() => {
    const first = value.firstOrderAmount * value.firstOrderMultiplier
    // 只计会被引擎消费的档（order 1..orderCount；order=N=第 N 次补仓，
    // order_count=补仓次数，2026-10-10 H3 口径）。与 lib/strategyUtils
    // calculateAddPositionTotal 同口径（此处内联以避免循环 import）。
    return value.addPositions
      .filter((pos) => pos.order >= 1 && pos.order <= value.orderCount)
      .reduce((sum, pos) => sum + first * pos.multiplier, first)
  }, [value.firstOrderAmount, value.firstOrderMultiplier, value.addPositions, value.orderCount])

  const isContract = market === 'contract'

  return (
    <div className={cn('space-y-4', className)}>
      {/* ── 开仓设置 ── */}
      <Section title="开仓设置">
        {/* ③ 进场触发：趋势定了方向之后，用哪个口径认定「现在进场」。
            cross_close=等 15m 收盘 MACD 金叉（旧默认，最迟）；dif_turn=DIF 由降转升即刻进；
            trend_breakout=收盘突破前 N 根高点（与 MACD 闸门互斥，回测胜率最高的一档）。 */}
        <div className="space-y-3 rounded-lg border border-quant-border p-3">
          <div>
            <div className="text-[11px] text-muted-foreground">③ 进场触发（何时算突破）</div>
            <div className="mt-0.5 text-[10px] leading-relaxed text-muted-foreground/70">
              方向由上面的趋势判定给出；这里只决定“等不等收盘”。
            </div>
          </div>
          <div className="grid grid-cols-3 gap-2">
            {(
              [
                { key: 'cross_close', label: '收盘金叉', desc: '等 K 线收盘且柱翻正，最迟' },
                { key: 'dif_turn', label: 'DIF 拐头', desc: 'DIF 由降转升即进，提前 1~2 根' },
                { key: 'trend_breakout', label: '趋势突破', desc: '收盘破前 N 根高点' },
              ] as const
            ).map((t) => (
              <button
                key={t.key}
                type="button"
                title={t.desc}
                onClick={() => update('openMacdTrigger', t.key)}
                className={cn(
                  'flex flex-col gap-1 rounded-lg border px-2 py-2 text-left transition-colors',
                  value.openMacdTrigger === t.key
                    ? 'border-quant-gold/30 bg-quant-gold/10 text-quant-gold'
                    : 'border-quant-border text-muted-foreground hover:text-foreground'
                )}
              >
                <span className="text-xs">{t.label}</span>
                <span className="text-[10px] leading-tight opacity-70">{t.desc}</span>
              </button>
            ))}
          </div>
          {value.openMacdTrigger === 'trend_breakout' && (
            <div className="w-1/2">
              <label className="text-[11px] text-muted-foreground mb-1.5 block">突破回看根数</label>
              <input
                type="number"
                min={1}
                max={20}
                value={value.openBreakoutLookback}
                onChange={(e) => update('openBreakoutLookback', Number(e.target.value))}
                className={inputCls}
              />
              <p className="mt-1 text-[10px] leading-relaxed text-muted-foreground/70">
                收盘价突破前 N 根高点即进；N=3 胜率 55.6%，N=1 触发更多（56.5%）。
              </p>
            </div>
          )}
        </div>

        {showOpenFields && (
          <>
        <div className="grid grid-cols-2 gap-4">
          <div>
            <label className="text-[11px] text-muted-foreground mb-1.5 block">首单额度 (USDT)</label>
            <input
              type="number"
              min={0.1}
              max={10000}
              step={0.1}
              value={value.firstOrderAmount}
              onChange={(e) => update('firstOrderAmount', Number(e.target.value))}
              className={inputCls}
            />
          </div>
          {isContract && (
            <div>
              <label className="text-[11px] text-muted-foreground mb-1.5 block">杠杆倍数</label>
              <input
                type="number"
                min={1}
                max={150}
                value={value.leverage}
                onChange={(e) => update('leverage', Number(e.target.value))}
                className={inputCls}
              />
            </div>
          )}
        </div>

        {isContract && (
          <div>
            <label className="text-[11px] text-muted-foreground mb-1.5 block">交易方向</label>
            <div className="flex gap-1 rounded-lg border border-quant-border overflow-hidden">
              {(['long', 'short', 'dual'] as const).map((d) => (
                <button
                  key={d}
                  type="button"
                  onClick={() => update('direction', d)}
                  className={cn(
                    'flex-1 py-2 text-xs font-medium transition-colors',
                    value.direction === d
                      ? 'bg-quant-gold/10 text-quant-gold'
                      : 'text-muted-foreground hover:text-foreground'
                  )}
                >
                  {d === 'long' ? '多' : d === 'short' ? '空' : '双向'}
                </button>
              ))}
            </div>
          </div>
        )}

        <div>
          <label className="text-[11px] text-muted-foreground mb-1.5 block">首单挂单价格 (USDT)</label>
          <input
            type="number"
            min={0}
            step="any"
            value={value.firstOrderPrice}
            onChange={(e) => update('firstOrderPrice', Math.max(0, Number(e.target.value) || 0))}
            className={inputCls}
          />
          <div className="text-[10px] text-muted-foreground mt-1">0 或留空 = 市价开仓；大于 0 时价格到位才开首单</div>
        </div>

        <div className="grid grid-cols-2 gap-4">
          <div>
            <label className="text-[11px] text-muted-foreground mb-1.5 block">首单加倍</label>
            <input
              type="number"
              min={0.1}
              max={10}
              step={0.1}
              value={value.firstOrderMultiplier}
              onChange={(e) => update('firstOrderMultiplier', Number(e.target.value))}
              className={inputCls}
            />
          </div>
          <div>
            <label className="text-[11px] text-muted-foreground mb-1.5 block">循环次数</label>
            <input
              type="number"
              min={1}
              value={value.loopCount}
              onChange={(e) => update('loopCount', Number(e.target.value))}
              className={inputCls}
            />
          </div>
        </div>

        <div>
          <label className="text-[11px] text-muted-foreground mb-1.5 block">循环类型</label>
          <div className="flex gap-2">
            {(
              [
                { key: 'single', label: '单次策略' },
                { key: 'cycle', label: '循环策略' },
              ] as const
            ).map((m) => (
              <button
                key={m.key}
                type="button"
                onClick={() => update('tradeCountMode', m.key)}
                className={cn(
                  'flex-1 py-2 rounded-lg text-xs border transition-colors',
                  value.tradeCountMode === m.key
                    ? 'bg-quant-gold/10 border-quant-gold/20 text-quant-gold'
                    : 'border-quant-border text-muted-foreground hover:text-foreground'
                )}
              >
                {m.label}
              </button>
            ))}
          </div>
        </div>
          </>
        )}

        {/* 趋势判定（方向闸门）：排在开仓指标之前——先定方向，再判进场。
            引擎侧 openIndicatorsConfirmed 的第一道闸门就是它，界面顺序与执行顺序一致。 */}
        <div className="space-y-3 rounded-lg border border-quant-border p-3">
          <div className="flex items-start justify-between gap-3">
            <div>
              <div className="text-[11px] text-muted-foreground">① 趋势判定（方向闸门）</div>
              <div className="mt-0.5 text-[10px] leading-relaxed text-muted-foreground/70">
                先定方向：EMA 快线在慢线上方且收盘价站上慢线才允许做多，反之为做空。
              </div>
            </div>
            <button
              type="button"
              onClick={() => update('openTrendEmaEnabled', !value.openTrendEmaEnabled)}
              className={cn(
                'shrink-0 px-3 py-1.5 rounded-lg text-xs border transition-colors',
                value.openTrendEmaEnabled
                  ? 'bg-quant-gold/10 border-quant-gold/30 text-quant-gold'
                  : 'border-quant-border text-muted-foreground hover:text-foreground'
              )}
            >
              {value.openTrendEmaEnabled ? '已启用' : '未启用'}
            </button>
          </div>
          <div className="grid grid-cols-2 gap-2">
            {(
              [
                { key: 'strict', label: '严格', desc: 'EMA 排列 + 收盘站边' },
                { key: 'dif_slope', label: 'DIF 斜率（提前）', desc: 'DIF 转向即放行' },
              ] as const
            ).map((m) => (
              <button
                key={m.key}
                type="button"
                disabled={!value.openTrendEmaEnabled}
                onClick={() => update('openTrendGateMode', m.key)}
                className={cn(
                  'flex flex-col gap-1 rounded-lg border px-2 py-2 text-left transition-colors',
                  value.openTrendGateMode === m.key
                    ? 'border-quant-gold/30 bg-quant-gold/10 text-quant-gold'
                    : 'border-quant-border text-muted-foreground hover:text-foreground',
                  !value.openTrendEmaEnabled && 'opacity-40'
                )}
              >
                <span className="text-xs">{m.label}</span>
                <span className="text-[10px] leading-tight opacity-70">{m.desc}</span>
              </button>
            ))}
          </div>
          {value.openTrendGateMode === 'dif_slope' && (
            <p className="text-[10px] leading-relaxed text-quant-gold/80">
              提前档：不等 EMA12/26 排列翻转，DIF 由升转降即可放行做空（反之做多）。入场更早，假信号更多。
            </p>
          )}
          <div className="grid grid-cols-3 gap-3">
            <div>
              <label className="text-[11px] text-muted-foreground mb-1.5 block">快线周期</label>
              <input
                type="number"
                min={1}
                max={500}
                value={value.trendEmaFast}
                onChange={(e) => update('trendEmaFast', Number(e.target.value))}
                disabled={!value.openTrendEmaEnabled}
                className={cn(inputCls, !value.openTrendEmaEnabled && 'opacity-40')}
              />
            </div>
            <div>
              <label className="text-[11px] text-muted-foreground mb-1.5 block">慢线周期</label>
              <input
                type="number"
                min={1}
                max={500}
                value={value.trendEmaSlow}
                onChange={(e) => update('trendEmaSlow', Number(e.target.value))}
                disabled={!value.openTrendEmaEnabled}
                className={cn(inputCls, !value.openTrendEmaEnabled && 'opacity-40')}
              />
            </div>
            <div>
              <label className="text-[11px] text-muted-foreground mb-1.5 block">监测周期</label>
              <select
                value={value.openTrendEmaPeriod}
                onChange={(e) => update('openTrendEmaPeriod', e.target.value as CRAParams['openTrendEmaPeriod'])}
                disabled={!value.openTrendEmaEnabled}
                className={cn(inputCls, !value.openTrendEmaEnabled && 'opacity-40')}
              >
                <option value="close">跟随主周期</option>
                <option value="5m">5 分钟</option>
                <option value="15m">15 分钟</option>
                <option value="30m">30 分钟</option>
                <option value="1h">1 小时</option>
                <option value="4h">4 小时</option>
              </select>
            </div>
          </div>
        </div>

        {/* 开仓指标（现货/合约一致：策略=指标+方向，可弹窗调参） */}
        <div className="space-y-2">
            <div className="text-[11px] text-muted-foreground">开仓指标（策略选择）</div>
            <IndicatorPicker
              indicator={value.openIndicator}
              params={value.openIndicatorParams}
              custom={value.openIndicatorCustom}
              strategyTile={
                strategyAddon
                  ? {
                      key: 'strategy',
                      label: strategyAddon.label,
                      desc: strategyAddon.desc ?? '策略自带入场信号（不设指标门槛）',
                      paramDefs: strategyAddon.paramDefs,
                      loading: strategyAddon.loading,
                      values: strategyAddon.values,
                      onConfirm: strategyAddon.onConfirm,
                    }
                  : null
              }
              onChange={(sel) => {
                // 选择器为唯一事实源：由选择派生引擎兼容键（旧 open_* 字段
                // 同步写入，供周期推断等既有消费方使用），复合指标锁定方向。
                onChange(withOpenIndicator(value, sel))
              }}
            />
          </div>

        {showOpenFields && (
          <>
        <div className="flex flex-wrap gap-3">
          {isContract && (
            <label className="flex items-center gap-2 text-xs text-muted-foreground">
              <input
                type="checkbox"
                checked={value.openDouble}
                onChange={(e) => update('openDouble', e.target.checked)}
                className="rounded"
              />
              开仓加倍
            </label>
          )}
          {isContract && (
            <label className="flex items-center gap-2 text-xs text-muted-foreground">
              <input
                type="checkbox"
                checked={value.followTrend}
                onChange={(e) => update('followTrend', e.target.checked)}
                className="rounded"
              />
              顺势而为
            </label>
          )}
        </div>
        {isContract && value.openDouble && (
          <div className="text-[10px] text-muted-foreground -mt-1">
            开仓加倍：首单成交金额×2（如 10U×5 倍杠杆由买 50U 变为买 100U）；补仓阶梯基数不变，仍按首单原始金额×倍数计算。
          </div>
        )}
        {isContract && value.followTrend && (
          <div className="text-[10px] text-muted-foreground -mt-1">
            顺势而为：仅双向（dual）模式生效——上一循环以被套状态结束（补仓 N 次）且新一轮换向开仓时，首单金额放大 min(N+1, 5) 倍（上限 5 倍）；
            同向新开或上轮无补仓不放大，补仓阶梯基数不变。单向（做多/做空）模式下该开关不影响下单量。
          </div>
        )}
          </>
        )}
      </Section>

      {/* ── 补仓设置（现货网格模式隐藏：ladder 由区间/格数自动生成） ── */}
      {!hideAddPosition && (
      <Section title="补仓设置">
        <div className="flex items-center gap-4">
          <label className="flex items-center gap-2 text-xs text-muted-foreground">
            <input
              type="checkbox"
              checked={value.enableAddPosition}
              onChange={(e) => update('enableAddPosition', e.target.checked)}
              className="rounded"
            />
            开启补仓
          </label>
          <div className="flex-1 grid grid-cols-2 gap-4">
            <div>
              <label className="text-[11px] text-muted-foreground mb-1.5 block">补仓次数</label>
              <input
                type="number"
                min={0}
                max={20}
                value={value.orderCount}
                onChange={(e) => update('orderCount', Number(e.target.value))}
                disabled={!value.enableAddPosition}
                className={cn(inputCls, !value.enableAddPosition && 'opacity-40')}
              />
            </div>
            <div>
              <label className="text-[11px] text-muted-foreground mb-1.5 block">补仓总金额 (USDT)</label>
              <div
                className={cn(
                  'w-full bg-quant-bg border border-quant-border rounded-lg px-3 py-2 text-xs',
                  !value.enableAddPosition && 'opacity-40'
                )}
              >
                {totalAddPosition.toFixed(2)}
              </div>
            </div>
          </div>
        </div>

        <div>
          <button
            type="button"
            disabled={!value.enableAddPosition}
            onClick={() => setShowAddPositionModal(true)}
            className={cn(
              'w-full flex items-center justify-center gap-2 py-2.5 rounded-lg border text-xs transition-colors',
              value.enableAddPosition
                ? 'border-quant-gold/30 text-quant-gold hover:bg-quant-gold/5'
                : 'border-quant-border text-muted-foreground opacity-40 cursor-not-allowed'
            )}
          >
            <Settings2 className="w-3.5 h-3.5" />
            配置补仓参数
          </button>
          <AddPositionModal
            open={showAddPositionModal}
            onClose={() => setShowAddPositionModal(false)}
            value={value.addPositions}
            onChange={(next) => update('addPositions', next)}
            disabled={!value.enableAddPosition}
            showEma={isContract}
          />
        </div>

        {isContract && (
          <div className="space-y-2">
            <div className="text-[11px] text-muted-foreground">补仓指标</div>
            <div className="space-y-2">
              <PeriodSelect
                label="补仓 MACD 监测"
                enabled={value.addMacdEnabled}
                period={value.addMacdPeriod}
                onToggle={(v) => update('addMacdEnabled', v)}
                onPeriodChange={(v) => update('addMacdPeriod', v)}
              />
              <PeriodSelect
                label="补仓 EMA 确认"
                enabled={value.addEmaEnabled}
                period={value.addEmaPeriod}
                onToggle={(v) => update('addEmaEnabled', v)}
                onPeriodChange={(v) => update('addEmaPeriod', v)}
              />
            </div>
            {value.addEmaEnabled && (
              <div className="text-[10px] text-muted-foreground -mt-1">
                补仓 EMA 确认为双闸：还需在「配置补仓参数」弹窗中为对应档打开 EMA 确认列，该档补仓才会要求
                EMA 确认（金叉或收盘价站上慢线）；档级未开的档位不受本开关影响。监测周期选「关闭」时不评估、直接放行。
              </div>
            )}
          </div>
        )}
      </Section>
      )}

      {/* ── 风控设置 ── */}
      <Section title="风控设置">
        <div className="flex items-center gap-4">
          <label className="flex items-center gap-2 text-xs text-muted-foreground">
            <input
              type="checkbox"
              checked={value.waterfallEnabled}
              onChange={(e) => update('waterfallEnabled', e.target.checked)}
              className="rounded"
            />
            开启防瀑布
          </label>
          <div className="flex-1">
            <label className="text-[11px] text-muted-foreground mb-1.5 block">防瀑布比例 (%)</label>
            <input
              type="number"
              min={0.5}
              max={20}
              step={0.5}
              value={value.waterfall}
              onChange={(e) => update('waterfall', Number(e.target.value))}
              disabled={!value.waterfallEnabled}
              className={cn(inputCls, !value.waterfallEnabled && 'opacity-40')}
            />
          </div>
        </div>
      </Section>

      {/* ── 止盈设置 ── */}
      <Section title="止盈设置">
        <div>
          <label className="text-[11px] text-muted-foreground mb-1.5 block">止盈方式</label>
          <div className="flex gap-2">
            {(
              [
                { key: 'full', label: '全仓止盈' },
                { key: 'tail', label: '尾单止盈' },
                { key: 'head_tail', label: '首尾止盈' },
              ] as const
            ).map((m) => (
              <button
                key={m.key}
                type="button"
                onClick={() => update('tpMethod', m.key)}
                className={cn(
                  'flex-1 py-2 rounded-lg text-xs border transition-colors',
                  value.tpMethod === m.key
                    ? 'bg-quant-gold/10 border-quant-gold/20 text-quant-gold'
                    : 'border-quant-border text-muted-foreground hover:text-foreground'
                )}
              >
                {m.label}
              </button>
            ))}
          </div>
          {/* 与引擎语义对齐（cra state.go 三态分支）：
              full=全仓均价达线全平；tail=仅尾档自身达线平尾档减仓；
              head_tail=首+尾档同达线平两档、中间档继续。 */}
          <p className="mt-1.5 text-[11px] leading-relaxed text-muted-foreground">
            {value.tpMethod === 'full' && '全仓盈利达止盈比例+回调后，卖出全部仓位。'}
            {value.tpMethod === 'tail' &&
              '最后一档补仓自身盈利达止盈比例+回调后，只卖出最后一档减仓，其余档位继续持仓。'}
            {value.tpMethod === 'head_tail' &&
              '首档与尾档同时盈利达止盈比例+回调后，卖出首档+尾档（如补满7仓时卖第1、7仓），中间档位继续持仓。'}
          </p>
          {/* 币富名词解释 #29：移动止盈开启后分仓止盈/首尾止盈失效，按全仓移动止盈执行。 */}
          {value.tpMode === 'moving' && value.tpMethod !== 'full' && (
            <p className="mt-1 text-[11px] text-quant-gold/80">
              移动止盈模式下{value.tpMethod === 'tail' ? '尾单止盈' : '首尾止盈'}不生效：开启移动止盈后按全仓移动止盈执行。
            </p>
          )}
        </div>

        <div>
          <label className="text-[11px] text-muted-foreground mb-1.5 block">止盈模式</label>
          <div className="flex gap-2">
            {(
              [
                { key: 'static', label: '静态止盈' },
                { key: 'moving', label: '移动止盈' },
              ] as const
            ).map((m) => (
              <button
                key={m.key}
                type="button"
                onClick={() => update('tpMode', m.key)}
                className={cn(
                  'flex-1 py-2 rounded-lg text-xs border transition-colors',
                  value.tpMode === m.key
                    ? 'bg-quant-gold/10 border-quant-gold/20 text-quant-gold'
                    : 'border-quant-border text-muted-foreground hover:text-foreground'
                )}
              >
                {m.label}
              </button>
            ))}
          </div>
        </div>

        {value.tpMode === 'static' && (
          <div className="grid grid-cols-2 gap-4">
            <div>
              <label className="text-[11px] text-muted-foreground mb-1.5 block">止盈比例 (%)</label>
              <input
                type="number"
                min={0.1}
                max={50}
                step={0.1}
                value={value.tpRatio}
                onChange={(e) => update('tpRatio', Number(e.target.value))}
                className={inputCls}
              />
            </div>
            <div>
              <label className="text-[11px] text-muted-foreground mb-1.5 block">盈利回调 (%)</label>
              <input
                type="number"
                min={0.01}
                max={0.5}
                step={0.01}
                value={value.profitCallback}
                onChange={(e) => update('profitCallback', Number(e.target.value))}
                className={inputCls}
              />
            </div>
          </div>
        )}

        {value.tpMode === 'moving' && (
          <div>
            <button
              type="button"
              onClick={() => setShowMovingTPModal(true)}
              className="w-full flex items-center justify-center gap-2 py-2.5 rounded-lg border border-quant-gold/30 text-quant-gold text-xs hover:bg-quant-gold/5 transition-colors"
            >
              <TrendingUp className="w-3.5 h-3.5" />
              配置移动止盈止损参数
            </button>
            <MovingTPModal
              open={showMovingTPModal}
              onClose={() => setShowMovingTPModal(false)}
              value={value.movingTPTiers}
              onChange={(next) => update('movingTPTiers', next)}
            />
          </div>
        )}

        {isContract && (
          <div className="space-y-3">
            <div className="flex items-center gap-3">
              <label className="text-[11px] text-muted-foreground">反向止盈</label>
              <select
                value={value.reverseTP}
                onChange={(e) => update('reverseTP', e.target.value as CRAIndicatorPeriod)}
                className="bg-quant-bg border border-quant-border rounded px-2 py-1 text-xs focus:outline-none focus:border-quant-gold"
              >
                {CRA_INDICATOR_PERIOD_OPTIONS.map((o) => (
                  <option key={o.value} value={o.value}>
                    {o.label}
                  </option>
                ))}
              </select>
            </div>
            <label className="flex items-center gap-2 text-xs text-muted-foreground">
              <input
                type="checkbox"
                checked={value.reverseSL}
                onChange={(e) => update('reverseSL', e.target.checked)}
                className="rounded"
              />
              反向止损
            </label>
            <div className="text-[10px] text-muted-foreground">
              反向止盈：未补仓且浮盈时，所选周期 MACD 出现反向交叉（多单死叉/空单金叉）即清仓；已补仓或浮亏时自动回到原止盈方式。
              反向止损：浮亏时出现反向信号直接清仓（不限补仓，反向止盈关闭时按工作周期判定）。
            </div>
          </div>
        )}
      </Section>

      {/* ── 止损设置 (合约) ── */}
      {isContract && (
        <Section title="止损设置">
          <label className="flex items-center gap-2 text-xs text-muted-foreground mb-3">
            <input
              type="checkbox"
              checked={value.stopLossEnabled}
              onChange={(e) => update('stopLossEnabled', e.target.checked)}
              className="rounded"
            />
            开启止损
          </label>

          <div className="space-y-4">
            <div>
              <label className="text-[11px] text-muted-foreground mb-1.5 block">止损类型</label>
              <div className="flex gap-1 rounded-lg border border-quant-border overflow-hidden">
                {(['ratio', 'amount', 'price'] as const).map((t) => (
                  <button
                    key={t}
                    type="button"
                    onClick={() => update('stopLossType', t)}
                    disabled={!value.stopLossEnabled}
                    className={cn(
                      'flex-1 py-2 text-xs font-medium transition-colors',
                      value.stopLossType === t
                        ? 'bg-quant-gold/10 text-quant-gold'
                        : 'text-muted-foreground hover:text-foreground',
                      !value.stopLossEnabled && 'opacity-40'
                    )}
                  >
                    {t === 'ratio' ? '比例止损' : t === 'amount' ? '金额止损' : '价格止损'}
                  </button>
                ))}
              </div>
            </div>

            <div className="grid grid-cols-2 gap-4">
              {value.stopLossType === 'ratio' && (
                <div>
                  <label className="text-[11px] text-muted-foreground mb-1.5 block">止损比例 (%)</label>
                  <input
                    type="number"
                    min={0}
                    max={100}
                    step={0.1}
                    value={value.stopLossRatio}
                    onChange={(e) => update('stopLossRatio', Number(e.target.value))}
                    disabled={!value.stopLossEnabled}
                    className={cn(inputCls, !value.stopLossEnabled && 'opacity-40')}
                  />
                </div>
              )}
              {value.stopLossType === 'amount' && (
                <div>
                  <label className="text-[11px] text-muted-foreground mb-1.5 block">止损金额 (USDT)</label>
                  <input
                    type="number"
                    min={0}
                    value={value.stopLossAmount}
                    onChange={(e) => update('stopLossAmount', Number(e.target.value))}
                    disabled={!value.stopLossEnabled}
                    className={cn(inputCls, !value.stopLossEnabled && 'opacity-40')}
                  />
                </div>
              )}
              {value.stopLossType === 'price' && (
                <div>
                  <label className="text-[11px] text-muted-foreground mb-1.5 block">止损价格 (USDT)</label>
                  <input
                    type="number"
                    min={0}
                    value={value.stopLossPrice}
                    onChange={(e) => update('stopLossPrice', Number(e.target.value))}
                    disabled={!value.stopLossEnabled}
                    className={cn(inputCls, !value.stopLossEnabled && 'opacity-40')}
                  />
                </div>
              )}
            </div>
          </div>
        </Section>
      )}

      {/* ── 燃烧设置 (合约) ── */}
      {isContract && (
        <Section title="燃烧设置">
          <div className="space-y-4">
            <div className="flex items-center gap-4">
              <label className="flex items-center gap-2 text-xs text-muted-foreground">
                <input
                  type="checkbox"
                  checked={value.burnGlobalEnabled}
                  onChange={(e) => update('burnGlobalEnabled', e.target.checked)}
                  className="rounded"
                />
                全局燃烧
              </label>
              <div className="flex-1">
                <label className="text-[11px] text-muted-foreground mb-1.5 block">触发补仓次数</label>
                <input
                  type="number"
                  min={1}
                  max={20}
                  value={value.burnGlobalThreshold}
                  onChange={(e) => update('burnGlobalThreshold', Number(e.target.value))}
                  disabled={!value.burnGlobalEnabled}
                  className={cn(inputCls, !value.burnGlobalEnabled && 'opacity-40')}
                />
              </div>
              {value.burnGlobalEnabled && (
                <div className="w-28">
                  <label className="text-[11px] text-muted-foreground mb-1.5 block">斩仓比例 (%)</label>
                  <input
                    type="number"
                    min={10}
                    max={90}
                    step={1}
                    value={value.burnGlobalCloseRatio}
                    onChange={(e) =>
                      update('burnGlobalCloseRatio', Math.min(90, Math.max(10, Number(e.target.value) || 10)))
                    }
                    className={inputCls}
                  />
                </div>
              )}
            </div>
            <div className="text-[10px] text-muted-foreground -mt-2">
              全局燃烧：补仓达设定次数时本循环触发一次——市价斩掉当前持仓的设定比例（斩仓比例，默认 50%，从浮亏最深的首档起核销），大幅下移均价、释放保证金。
              币富原版是用其它盈利币兑的盈利来抵消这笔亏损（跨币种燃烧）；本系统单实例单币种运行，引擎拿不到其它实例的盈利数据，
              故为保守实现：斩仓亏损真实实现，收益是仓位解压（均价下移、解套门槛降低）。
            </div>

            <div className="flex items-center gap-4">
              <label className="flex items-center gap-2 text-xs text-muted-foreground">
                <input
                  type="checkbox"
                  checked={value.burnDualEnabled}
                  onChange={(e) => update('burnDualEnabled', e.target.checked)}
                  className="rounded"
                />
                对向燃烧
              </label>
              <div className="flex-1">
                <label className="text-[11px] text-muted-foreground mb-1.5 block">触发补仓次数</label>
                <input
                  type="number"
                  min={1}
                  max={20}
                  value={value.burnDualThreshold}
                  onChange={(e) => update('burnDualThreshold', Number(e.target.value))}
                  disabled={!value.burnDualEnabled}
                  className={cn(inputCls, !value.burnDualEnabled && 'opacity-40')}
                />
              </div>
            </div>
            <div className="text-[10px] text-muted-foreground -mt-2">
              对向燃烧：补仓达设定次数时本循环触发一次——市价斩掉首单档（浮亏最深的一档），下移均价、释放保证金。
              币富原版是自动开一笔顺势对向单、用其盈利抵消首单浮亏（顺势单不占在线单数）；本系统为每循环单侧持仓模型，
              无法并行持有对向仓，故斩仓亏损真实实现。两种燃烧各自每循环至多触发一次，优先级低于止损/反向出场/止盈；
              斩仓卖出被交易所或风控拒绝（如低于最小卖出限额）时会自动重试并如实记日志，不会静默假成功。仅合约生效。
            </div>
          </div>
        </Section>
      )}
    </div>
  )
}

// Backend expects decimal ratios; the UI stores user-friendly percentages.

interface ApiAddPositionItem {
  order: number
  multiplier: number
  spread: number
  callback: number
  ema_enabled: boolean
}

interface ApiMovingTPTier {
  ratio: number
  drawback: number
}

interface ApiPayload {
  first_order_price: number
  first_order_amount: number
  first_order_multiplier: number
  trade_count_mode: 'single' | 'cycle'
  loop_count: number
  enable_add_position: boolean
  order_count: number
  add_positions: ApiAddPositionItem[]
  take_profit_method: 'full' | 'tail' | 'head_tail'
  tp_mode: 'static' | 'moving'
  take_profit_ratio: number
  profit_callback: number
  moving_take_profit_tiers: ApiMovingTPTier[]
  open_macd_enabled: boolean
  open_macd_period: CRAIndicatorPeriod
  open_indicator?: string
  indicator_params?: Record<string, unknown>
  open_counter_ema_enabled: boolean
  open_counter_ema_period: CRAIndicatorPeriod
  open_trend_ema_enabled: boolean
  open_trend_ema_period: CRAIndicatorPeriod
  open_macd_trigger?: 'cross_close' | 'dif_turn' | 'trend_breakout'
  open_breakout_lookback?: number
  open_trend_gate_mode?: 'strict' | 'dif_slope' 
  open_bollinger_enabled: boolean
  open_bollinger_period: CRAIndicatorPeriod
  add_macd_enabled: boolean
  add_macd_period: CRAIndicatorPeriod
  add_ema_enabled: boolean
  add_ema_period: CRAIndicatorPeriod
  waterfall_enabled: boolean
  waterfall_protection: number
  stop_loss_enabled: boolean
  stop_loss_type: 'ratio' | 'amount' | 'price'
  stop_loss_ratio: number
  stop_loss_amount: number
  stop_loss_price: number
  reverse_take_profit_period: CRAIndicatorPeriod
  reverse_stop_loss: boolean
  burn_global_enabled: boolean
  burn_global_threshold: number
  burn_global_close_ratio: number
  burn_dual_enabled: boolean
  burn_dual_threshold: number
  open_double: boolean
  follow_trend: boolean
  leverage: number
  direction: 'long' | 'short' | 'dual'
}

/** 将 CRAParams 转换为后端 API 所需的 snake_case 参数对象（百分比转小数） */
export function craParamsToApiPayload(p: CRAParams): ApiPayload {
  return {
    first_order_price: p.firstOrderPrice,
    first_order_amount: p.firstOrderAmount,
    first_order_multiplier: p.firstOrderMultiplier,
    trade_count_mode: p.tradeCountMode,
    loop_count: p.loopCount,
    enable_add_position: p.enableAddPosition,
    order_count: p.orderCount,
    add_positions: p.addPositions.map((ap) => ({
      order: ap.order,
      multiplier: ap.multiplier,
      spread: percentToDecimal(ap.spread),
      callback: percentToDecimal(ap.callback),
      ema_enabled: ap.emaEnabled ?? false,
    })),
    take_profit_method: p.tpMethod,
    tp_mode: p.tpMode,
    take_profit_ratio: percentToDecimal(p.tpRatio),
    profit_callback: percentToDecimal(p.profitCallback),
    moving_take_profit_tiers: p.movingTPTiers.map((t) => ({
      ratio: percentToDecimal(t.ratio),
      drawback: percentToDecimal(t.drawback),
    })),
    // 开仓指标：选择器为唯一事实源（选择器派生优先，旧字段回退）。
    ...(() => {
      if (p.openIndicator && p.openIndicator !== 'none') {
        const cfg = buildOpenIndicatorConfig(p.openIndicator, p.openIndicatorParams, p.openIndicatorCustom)
        return {
          open_macd_enabled: cfg.open_macd_enabled,
          open_macd_period: cfg.open_macd_period as ApiPayload['open_macd_period'],
          open_counter_ema_enabled: cfg.open_counter_ema_enabled,
          open_counter_ema_period: cfg.open_counter_ema_period as ApiPayload['open_counter_ema_period'],
          open_trend_ema_enabled: cfg.open_trend_ema_enabled,
          open_trend_ema_period: cfg.open_trend_ema_period as ApiPayload['open_trend_ema_period'],
          open_bollinger_enabled: cfg.open_bollinger_enabled,
          open_bollinger_period: cfg.open_bollinger_period as ApiPayload['open_bollinger_period'],
          open_indicator: cfg.open_indicator,
          open_macd_trigger: p.openMacdTrigger,
          open_breakout_lookback: p.openBreakoutLookback,
          open_trend_gate_mode: p.openTrendGateMode,
          indicator_params: p.openTrendEmaEnabled
            ? {
                ...(cfg.indicator_params ?? {}),
                trend_ema: { fast: p.trendEmaFast, slow: p.trendEmaSlow, period: p.openTrendEmaPeriod },
              }
            : cfg.indicator_params,
        }
      }
      return {
        open_macd_enabled: p.openMacdEnabled,
        open_macd_trigger: p.openMacdTrigger,
        open_breakout_lookback: p.openBreakoutLookback,
        open_trend_gate_mode: p.openTrendGateMode,
        open_macd_period: p.openMacdPeriod,
        open_counter_ema_enabled: p.openCounterEmaEnabled,
        open_counter_ema_period: p.openCounterEmaPeriod,
        open_trend_ema_enabled: p.openTrendEmaEnabled,
        open_trend_ema_period: p.openTrendEmaPeriod,
        open_bollinger_enabled: p.openBollingerEnabled,
        open_bollinger_period: p.openBollingerPeriod,
        indicator_params: p.openTrendEmaEnabled
          ? { trend_ema: { fast: p.trendEmaFast, slow: p.trendEmaSlow, period: p.openTrendEmaPeriod } }
          : undefined,
      }
    })(),
    add_macd_enabled: p.addMacdEnabled,
    add_macd_period: p.addMacdPeriod,
    add_ema_enabled: p.addEmaEnabled,
    add_ema_period: p.addEmaPeriod,
    waterfall_enabled: p.waterfallEnabled,
    waterfall_protection: percentToDecimal(p.waterfall),
    stop_loss_enabled: p.stopLossEnabled,
    stop_loss_type: p.stopLossType,
    stop_loss_ratio: percentToDecimal(p.stopLossRatio),
    stop_loss_amount: p.stopLossAmount,
    stop_loss_price: p.stopLossPrice,
    reverse_take_profit_period: p.reverseTP,
    reverse_stop_loss: p.reverseSL,
    burn_global_enabled: p.burnGlobalEnabled,
    burn_global_threshold: p.burnGlobalThreshold,
    burn_global_close_ratio: percentToDecimal(p.burnGlobalCloseRatio),
    burn_dual_enabled: p.burnDualEnabled,
    burn_dual_threshold: p.burnDualThreshold,
    open_double: p.openDouble,
    follow_trend: p.followTrend,
    leverage: p.leverage,
    direction: p.direction,
  }
}

/** 将后端 API 返回的 snake_case 参数对象转换为 CRAParams（小数转百分比） */
export function apiPayloadToCraParams(payload: Partial<ApiPayload>): CRAParams {
  const base = DEFAULT_CRA_PARAMS
  // 预计算指标检测：存量顺势多/空记录回退 ema_cross 时带方向提示。
  const detRef = { current: detectOpenIndicator(payload as Record<string, unknown>) }
  return {
    firstOrderPrice: payload.first_order_price ?? base.firstOrderPrice,
    firstOrderAmount: payload.first_order_amount ?? base.firstOrderAmount,
    firstOrderMultiplier: payload.first_order_multiplier ?? base.firstOrderMultiplier,
    tradeCountMode: payload.trade_count_mode ?? base.tradeCountMode,
    loopCount: payload.loop_count ?? base.loopCount,
    enableAddPosition: payload.enable_add_position ?? base.enableAddPosition,
    orderCount: payload.order_count ?? base.orderCount,
    addPositions: (payload.add_positions ?? base.addPositions).map((ap) => {
      // Support both the legacy `ema` key and the backend `ema_enabled` key.
      const rawItem = ap as AddPositionItem & { ema_enabled?: boolean }
      const emaEnabled = rawItem.ema_enabled ?? rawItem.emaEnabled ?? false
      return {
        order: ap.order,
        multiplier: ap.multiplier,
        spread: decimalToPercent(ap.spread, PERCENTAGE_FIELD_THRESHOLDS.addPositionSpread),
        callback: decimalToPercent(ap.callback, PERCENTAGE_FIELD_THRESHOLDS.addPositionCallback),
        emaEnabled,
      }
    }),
    tpMethod: payload.take_profit_method ?? base.tpMethod,
    tpMode: payload.tp_mode ?? base.tpMode,
    tpRatio: decimalToPercent(payload.take_profit_ratio ?? base.tpRatio, PERCENTAGE_FIELD_THRESHOLDS.tpRatio),
    profitCallback: decimalToPercent(
      payload.profit_callback ?? base.profitCallback,
      PERCENTAGE_FIELD_THRESHOLDS.profitCallback
    ),
    movingTPTiers: (payload.moving_take_profit_tiers ?? base.movingTPTiers).map((t) => ({
      ratio: decimalToPercent(t.ratio, PERCENTAGE_FIELD_THRESHOLDS.movingTPRatio),
      drawback: decimalToPercent(t.drawback, PERCENTAGE_FIELD_THRESHOLDS.movingTPDrawback),
    })),
    ...(() => {
      const det = detRef.current
      // 新键（open_indicator）优先；缺省时按旧 enabled 键回退推导。
      if (det.indicator !== 'none') {
        return {
          openIndicator: det.indicator,
          openIndicatorParams: det.params,
          openIndicatorCustom: det.custom,
        }
      }
      return {
        openIndicator: base.openIndicator,
        openIndicatorParams: base.openIndicatorParams,
        openIndicatorCustom: base.openIndicatorCustom,
      }
    })(),
    openMacdEnabled: payload.open_macd_enabled ?? base.openMacdEnabled,
    openMacdPeriod: payload.open_macd_period ?? base.openMacdPeriod,
    openCounterEmaEnabled: payload.open_counter_ema_enabled ?? base.openCounterEmaEnabled,
    openCounterEmaPeriod: payload.open_counter_ema_period ?? base.openCounterEmaPeriod,
    openTrendEmaEnabled: payload.open_trend_ema_enabled ?? base.openTrendEmaEnabled,
    openTrendEmaPeriod: payload.open_trend_ema_period ?? base.openTrendEmaPeriod,
    openTrendGateMode:
      (payload.open_trend_gate_mode as CRAParams['openTrendGateMode'] | undefined) ??
      (payload as any).open_trend_gate_mode ??
      base.openTrendGateMode,
    openMacdTrigger:
      (payload.open_macd_trigger as CRAParams['openMacdTrigger'] | undefined) ??
      (payload as any).open_macd_trigger ??
      base.openMacdTrigger,
    openBreakoutLookback: Number(
      payload.open_breakout_lookback ?? (payload as any).open_breakout_lookback ?? base.openBreakoutLookback
    ),
    trendEmaFast: Number(
      ((payload.indicator_params as Record<string, any> | undefined)?.trend_ema as any)?.fast ??
        (payload as any).ema_fast ??
        base.trendEmaFast
    ),
    trendEmaSlow: Number(
      ((payload.indicator_params as Record<string, any> | undefined)?.trend_ema as any)?.slow ??
        (payload as any).ema_slow ??
        base.trendEmaSlow
    ),
    openBollingerEnabled: payload.open_bollinger_enabled ?? base.openBollingerEnabled,
    openBollingerPeriod: payload.open_bollinger_period ?? base.openBollingerPeriod,
    addMacdEnabled: payload.add_macd_enabled ?? base.addMacdEnabled,
    addMacdPeriod: payload.add_macd_period ?? base.addMacdPeriod,
    addEmaEnabled: payload.add_ema_enabled ?? base.addEmaEnabled,
    addEmaPeriod: payload.add_ema_period ?? base.addEmaPeriod,
    waterfallEnabled: payload.waterfall_enabled ?? base.waterfallEnabled,
    waterfall: decimalToPercent(payload.waterfall_protection ?? base.waterfall, PERCENTAGE_FIELD_THRESHOLDS.waterfall),
    stopLossEnabled: payload.stop_loss_enabled ?? base.stopLossEnabled,
    stopLossType: payload.stop_loss_type ?? base.stopLossType,
    stopLossRatio: decimalToPercent(
      payload.stop_loss_ratio ?? base.stopLossRatio,
      PERCENTAGE_FIELD_THRESHOLDS.stopLossRatio
    ),
    stopLossAmount: payload.stop_loss_amount ?? base.stopLossAmount,
    stopLossPrice: payload.stop_loss_price ?? base.stopLossPrice,
    reverseTP: payload.reverse_take_profit_period ?? base.reverseTP,
    reverseSL: payload.reverse_stop_loss ?? base.reverseSL,
    burnGlobalEnabled: payload.burn_global_enabled ?? base.burnGlobalEnabled,
    burnGlobalThreshold: payload.burn_global_threshold ?? base.burnGlobalThreshold,
    burnGlobalCloseRatio: decimalToPercent(
      payload.burn_global_close_ratio ?? base.burnGlobalCloseRatio,
      PERCENTAGE_FIELD_THRESHOLDS.burnGlobalCloseRatio
    ),
    burnDualEnabled: payload.burn_dual_enabled ?? base.burnDualEnabled,
    burnDualThreshold: payload.burn_dual_threshold ?? base.burnDualThreshold,
    openDouble: payload.open_double ?? base.openDouble,
    followTrend: payload.follow_trend ?? base.followTrend,
    leverage: payload.leverage ?? base.leverage,
    direction: payload.direction ?? detRef.current?.directionHint ?? base.direction,
  }
}
