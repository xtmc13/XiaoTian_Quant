import { useEffect, useMemo, useRef, useState, type Dispatch, type SetStateAction } from 'react'
import { useQuery } from '@tanstack/react-query'
import { cn } from '@/lib/utils'
import { toast } from '@/lib/useToast'
import { useI18nSafe } from '@/i18n'
import { strategyApi, configApi } from '@/lib/api'
import { useStrategyData } from '@/hooks/useStrategyData'
import { SectionCard } from '@/components/ui/SectionCard'
import { CRAParamForm, craParamsToApiPayload, withOpenIndicator, type CRAParams } from './CRAParamForm'
import { ExchangeSelectModal } from './ExchangeSelectModal'
import { DynamicParamField, STRAT_TYPES, TIMEFRAMES, INDICATOR_STRAT_SHORTCUTS } from './StrategyFormFields'
import { defaultIndicatorParams, type OpenIndicatorKey } from './indicatorPresets'
import { STRATEGY_PRESETS, type Preset } from './StrategyPresets'
import { createDefaultCRAParams, isCRAStrategyType, CRA_FEATURE_KEYS, applyServerStrategyDefaults, calculateAddPositionTotal } from '@/lib/strategyUtils'
import type { StrategyParamDefs, ExchangeConfiguredStatus, AddPositionItem } from '@/types'
import { CheckCircle2, Globe, Activity, AlertTriangle } from 'lucide-react'

/**
 * 策略创建表单复用层：hook 承载全部状态/校验/提交逻辑，
 * StrategyCreateFormSections 渲染四个锚点区块（快速预设/基础信息/参数·指标与壳/
 * 消息通知）。StrategyCreatePanel（弹窗壳）与 CreateStrategyPage（/create 独立页）
 * 共用同一份实现，避免逻辑双份漂移。
 *
 * 策略身份 = 市场（spot/contract）+ 指标选择 + 壳参数：strategyType 不再由用户
 * 选择，hook 内自动派生（contract→cra_contract，spot→cra_spot）。initialType
 * 仅用于兼容入口（侧边栏类型快捷按钮/编辑回写）：传入非 cra 原值时保留不改。
 *
 * 锚点 id：create-sec-presets / create-sec-basic / create-sec-params / create-sec-exec
 */

export const CREATE_SECTION_IDS = ['create-sec-presets', 'create-sec-basic', 'create-sec-params', 'create-sec-exec'] as const

/** 旧类型 → 市场映射（兼容入口用：侧边栏类型快捷按钮等；创建表单本身不再选类型）。 */
export function marketTypeFromType(strategyType: string): 'spot' | 'contract' {
  const contractTypes = [
    'cra_contract',
    'trend_long',
    'trend_short',
    'counter_stable',
    'counter_safe',
    'high_frequency',
    'head_tail_arbitrage',
  ]
  return contractTypes.includes(strategyType) ? 'contract' : 'spot'
}

/** 策略类型自动派生：策略身份 = 市场 + 指标 + 壳参数（类型下拉已移除）。 */
export function deriveStrategyType(market: 'spot' | 'contract'): string {
  return market === 'contract' ? 'cra_contract' : 'cra_spot'
}

/** 现货策略类型参数档案：选中类型即套用（联动逻辑同"快速预设"，可继续微调）。
 * addPositions 为 UI 百分比单位（craParamsToApiPayload 负责转小数）。 */
/** 现货网格参数状态（cra_spot 模式的语义来源；区间为用户输入字符串）。 */
export interface SpotGridState {
  priceLower: string
  priceUpper: string
  gridCount: number
  perGridAmount: number
}

export type SpotTypeProfile =
  | { kind: 'grid'; gridCount: number; perGridAmount: number }
  | { kind: 'ladder'; firstOrderAmount: number; addPositions: AddPositionItem[] }

function buildLadder(multipliers: number[], stepPct: number, callbackPct: number): AddPositionItem[] {
  // spread 等差：第 i 层 = i × 每层步长（%）；callback 各层一致。
  return multipliers.map((m, i) => ({ order: i + 1, multiplier: m, spread: stepPct * (i + 1), callback: callbackPct }))
}

export const SPOT_TYPE_PROFILES: Record<string, SpotTypeProfile> = {
  // 现货网格：语义 = 网格参数（区间/格数/每格金额），由 SpotGridState 承载；
  // 提交时生成等差 add_positions 映射（见 buildSpotGridLadder）。
  cra_spot: { kind: 'grid', gridCount: 5, perGridAmount: 50 },
  martin_trend: { kind: 'ladder', firstOrderAmount: 20, addPositions: buildLadder([1, 2, 4, 8, 16, 32, 64], 3, 0.5) },
  wallstreet: { kind: 'ladder', firstOrderAmount: 30, addPositions: buildLadder([1, 1, 2, 3, 5, 8, 13, 21], 2.5, 0.5) },
  aggressive: { kind: 'ladder', firstOrderAmount: 10, addPositions: buildLadder([1, 1, 1, 1, 1, 1, 1, 1, 1, 1], 1.5, 0.3) },
}

export function isGridProfile(p: SpotTypeProfile | undefined): p is Extract<SpotTypeProfile, { kind: 'grid' }> {
  return !!p && p.kind === 'grid'
}

/** ladder 档案展开为 CRAParams 补丁（首单倍数恒 1；orderCount 跟随档数）。网格档案走 SpotGridState。 */
export function expandSpotProfile(profile: Extract<SpotTypeProfile, { kind: 'ladder' }>): Partial<CRAParams> {
  return {
    firstOrderAmount: profile.firstOrderAmount,
    firstOrderMultiplier: 1,
    addPositions: profile.addPositions,
    orderCount: profile.addPositions.length,
  }
}

/** 现货网格 ladder 生成（UI 百分比单位）：spread_i% = i × (upper-lower)/upper/格数 ×100，
 * callback 0.3%，multiplier 1。档数 = 格数（order 1..grids，与引擎"order=N=第 N 次
 * 补仓、order_count=补仓次数"口径一致，2026-10-10 H3）：首单占顶格，N 格逐档补到
 * 区间下沿。提交时 craParamsToApiPayload 负责转小数。 */
export function buildSpotGridLadder(lower: number, upper: number, grids: number): AddPositionItem[] {
  const stepPct = ((upper - lower) / upper / grids) * 100
  return Array.from({ length: grids }, (_, i) => ({
    order: i + 1,
    multiplier: 1,
    spread: stepPct * (i + 1),
    callback: 0.3,
  }))
}

// Derive the strategy bar timeframe from enabled indicator periods.
// 只由开仓指标周期推导（开仓判定节奏 = 工作周期）：补仓/反向监测周期经
// 引擎多周期供给（Timeframes/BarProvider）独立订阅，不应拖低工作周期——
// 否则开仓评估节奏会被补仓周期带着走（2026-10-10 用户指出）。
const PERIOD_ORDER: Record<string, number> = {
  '1m': 1,
  '5m': 2,
  '15m': 3,
  '30m': 4,
  '1h': 5,
  '4h': 6,
  '8h': 7,
  '1d': 8,
  close: 99,
}
export function deriveTimeframeFromCRA(params: CRAParams): string {
  const candidates: string[] = []
  if (params.openMacdEnabled && params.openMacdPeriod !== 'close') candidates.push(params.openMacdPeriod)
  if (params.openCounterEmaEnabled && params.openCounterEmaPeriod !== 'close')
    candidates.push(params.openCounterEmaPeriod)
  if (params.openTrendEmaEnabled && params.openTrendEmaPeriod !== 'close') candidates.push(params.openTrendEmaPeriod)
  if (params.openBollingerEnabled && params.openBollingerPeriod !== 'close') candidates.push(params.openBollingerPeriod)

  if (candidates.length === 0) return ''
  return candidates.sort((a, b) => PERIOD_ORDER[a] - PERIOD_ORDER[b])[0]
}

export function strategyTypeLabel(strategyType: string, market: 'spot' | 'contract'): string {
  const option = STRAT_TYPES[market].find((t) => t.value === strategyType)
  return option?.label || strategyType
}

// Strategy types rendered entirely by CRAParamForm; no dynamic params needed.
const CRA_ONLY_TYPES = new Set(['cra_contract', 'cra_spot', 'trend_long', 'trend_short'])

export interface StrategyCreateFormState {
  market: 'spot' | 'contract'
  /** 派生（或用户改选/initialType 覆盖）后的策略类型，提交 payload 用。 */
  strategyType: string
  /** 改选策略类型（现货：现货网格/马丁趋势/华尔街/激进）。 */
  setStrategyType: (t: string) => void
  /** 类型锁定（三级选项/编辑进入）：true 时界面不显示类型下拉。 */
  typeLocked: boolean
  presetIndicator: OpenIndicatorKey | null
  name: string
  setName: Dispatch<SetStateAction<string>>
  symbol: string
  setSymbol: Dispatch<SetStateAction<string>>
  timeframe: string
  setTimeframe: Dispatch<SetStateAction<string>>
  selectedExchanges: string[]
  setSelectedExchanges: Dispatch<SetStateAction<string[]>>
  /** 保证金模式（仅合约；现货语义固定全仓，不落逐仓）。 */
  marginMode: 'cross' | 'isolated'
  setMarginMode: Dispatch<SetStateAction<'cross' | 'isolated'>>
  showExchangeModal: boolean
  setShowExchangeModal: Dispatch<SetStateAction<boolean>>
  configuredExchanges: Record<string, ExchangeConfiguredStatus> | undefined
  notifyChannels: string[]
  setNotifyChannels: Dispatch<SetStateAction<string[]>>
  /** 执行方式：模拟盘/实盘（实盘需服务端 trading.live_enabled 总闸）。 */
  executionMode: 'paper' | 'live'
  setExecutionMode: Dispatch<SetStateAction<'paper' | 'live'>>
  saveAsDefault: boolean
  setSaveAsDefault: Dispatch<SetStateAction<boolean>>
  craParams: CRAParams
  setCraParams: Dispatch<SetStateAction<CRAParams>>
  presetKey: string | null
  applyPreset: (preset: Preset) => void
  paramDefs: StrategyParamDefs['params']
  paramDefsLoading: boolean
  dynamicParams: Record<string, unknown>
  setDynamicParams: Dispatch<SetStateAction<Record<string, unknown>>>
  totalAddPosition: number
  /** 现货网格参数（cra_spot 模式）：区间/格数/每格金额，onChange 已同步 craParams。 */
  spotGrid: SpotGridState
  setSpotGrid: (patch: Partial<SpotGridState>) => void
  /** 现货网格即时校验文案（null=通过）。 */
  spotGridError: string | null
  isSubmitting: boolean
  handleSubmit: () => Promise<void>
}

export interface StrategyCreateFormOptions {
  /** 兼容覆盖：编辑回写或旧快捷入口传入非 cra 原类型时保留该值（创建场景不传）。 */
  initialType?: string
  /** 编辑模式：存在时保存走 update 而非 create。 */
  editId?: string
  /** 编辑回填：记录 config_json 解析结果（现货网格自定义键优先还原，CRA 键回退）。 */
  initialConfig?: Record<string, unknown>
  /** 类型锁定：经三级选项/编辑进入时不再显示策略类型下拉（用户已选定）。 */
  lockType?: boolean
  /** 指标策略快捷入口预选开仓指标（?indicator=xx）：仅创建场景、仅
   *  INDICATOR_STRAT_SHORTCUTS 中的合法值（ema_cross/macd/rsi/bollinger）生效；
   *  编辑回填优先于预选。 */
  initialIndicator?: string
}

export function useStrategyCreateForm(
  market: 'spot' | 'contract',
  onSaved: () => void,
  options?: StrategyCreateFormOptions
): StrategyCreateFormState {
  const initialType = options?.initialType
  const editId = options?.editId
  // 指标策略快捷入口预选开仓指标（?indicator=xx）：仅创建场景、仅快捷卡
  // 合法值生效；编辑回填（页面 effect 直填 craParams）在 reset 之后执行，天然优先。
  const presetIndicator = useMemo<OpenIndicatorKey | null>(() => {
    if (editId || !options?.initialIndicator) return null
    const ind = options.initialIndicator
    return INDICATOR_STRAT_SHORTCUTS.some((s) => s.indicator === ind) ? (ind as OpenIndicatorKey) : null
  }, [editId, options?.initialIndicator])
  const withPresetIndicator = (p: CRAParams): CRAParams =>
    presetIndicator
      ? withOpenIndicator(p, { indicator: presetIndicator, params: defaultIndicatorParams(presetIndicator), custom: null })
      : p
  // 类型锁定：经三级选项（?type=xx）或编辑（?id=xx）进入时类型已确定，
  // 基础信息不再显示类型下拉（用户 2026-09-30："策略选择进来了就不要再选择策略了"）。
  const typeLocked = !!initialType
  // 类型默认按市场派生（contract→cra_contract，spot→cra_spot）；用户可用
  // setStrategyType 在表单里改选（如现货的 马丁趋势/华尔街/激进），编辑时
  // initialType 作为初始值且不强制覆盖用户改选。
  const derivedType = useMemo(() => deriveStrategyType(market), [market])
  const [typeOverride, setTypeOverride] = useState<string | null>(null)
  const strategyType = typeOverride ?? initialType ?? derivedType
  // 现货改选类型 → 同时套用对应参数档案（合约类型不联动；编辑回填不走这里）。
  const setStrategyType = (t: string) => {
    setTypeOverride(t)
    const profile = market === 'spot' ? SPOT_TYPE_PROFILES[t] : undefined
    if (isGridProfile(profile)) {
      // 现货网格档案 = 网格参数（格数/每格金额）；区间保留用户输入。
      setSpotGrid({ gridCount: profile.gridCount, perGridAmount: profile.perGridAmount })
    } else if (profile) {
      setCraParams((prev) => ({ ...prev, ...expandSpotProfile(profile) }))
    }
  }
  // 市场切换时清除改选，跟随新市场默认值
  useEffect(() => setTypeOverride(null), [market])
  const { create } = useStrategyData()
  const [isSubmitting, setIsSubmitting] = useState(false)

  const {
    data: configuredExchanges,
    isError: isExchangesError,
    error: exchangesError,
  } = useQuery({
    queryKey: ['configured-exchanges'],
    queryFn: () => configApi.exchangesConfigured(),
    staleTime: 30000,
  })

  useEffect(() => {
    if (isExchangesError && exchangesError) {
      toast(
        'error',
        '交易所配置加载失败: ' + (exchangesError instanceof Error ? exchangesError.message : String(exchangesError))
      )
    }
  }, [isExchangesError, exchangesError])

  // Basic fields
  const [name, setName] = useState('')
  const [symbol, setSymbol] = useState('BTCUSDT')
  const [timeframe, setTimeframe] = useState('')
  const [selectedExchanges, setSelectedExchanges] = useState<string[]>([])
  // 保证金模式（L12）：此前创建硬编码 cross、编辑回填不读，逐仓配置无法表达。
  const [marginMode, setMarginMode] = useState<'cross' | 'isolated'>('cross')
  const [showExchangeModal, setShowExchangeModal] = useState(false)
  const [notifyChannels, setNotifyChannels] = useState<string[]>(['browser'])
  // 执行方式默认模拟盘；实盘卡片需确认且过服务端 live_enabled 总闸（后端
  // 拒绝时回退并提示 forced_paper）。c6b9940 曾下线该入口，2026-10-03 按用户
  // 要求恢复（与 SpotStrategyForm 的选择器同构）。
  const [executionMode, setExecutionMode] = useState<'paper' | 'live'>('paper')
  const [saveAsDefault, setSaveAsDefault] = useState(false)

  // CRA params
  const [craParams, setCraParams] = useState<CRAParams>(() => createDefaultCRAParams(market))
  const [presetKey, setPresetKey] = useState<string | null>(null)

  // 现货网格参数（cra_spot 的语义来源；onChange 同步推导 craParams ladder 与自定义键）
  const [spotGrid, setSpotGridState] = useState<SpotGridState>({
    priceLower: '',
    priceUpper: '',
    gridCount: 5,
    perGridAmount: 50,
  })

  const setSpotGrid = (patch: Partial<SpotGridState>) => {
    const next = { ...spotGrid, ...patch }
    setSpotGridState(next)
    // 同步映射进 craParams：每格金额→firstOrderAmount、格数→orderCount、
    // 区间+格数→等差 add_positions（区间未填好前保留现状）。
    const lo = parseFloat(next.priceLower)
    const hi = parseFloat(next.priceUpper)
    setCraParams((prev) => ({
      ...prev,
      firstOrderAmount: next.perGridAmount,
      firstOrderMultiplier: 1,
      orderCount: next.gridCount,
      addPositions:
        isFinite(lo) && lo > 0 && isFinite(hi) && hi > lo && next.gridCount >= 2
          ? buildSpotGridLadder(lo, hi, next.gridCount)
          : prev.addPositions,
    }))
  }

  // 现货网格即时校验（提交时硬拦 + 表单内提示）
  const spotGridError = useMemo(() => {
    const lo = parseFloat(spotGrid.priceLower)
    const hi = parseFloat(spotGrid.priceUpper)
    if (!isFinite(lo) || lo <= 0) return '请输入有效的价格区间下限（正数）'
    if (!isFinite(hi) || hi <= lo) return '价格区间上限必须大于下限'
    if (!Number.isInteger(spotGrid.gridCount) || spotGrid.gridCount < 2 || spotGrid.gridCount > 200)
      return '格数必须在 2-200 之间'
    if (!(spotGrid.perGridAmount > 0)) return '每格金额必须大于 0'
    return null
  }, [spotGrid])

  // Dynamic params
  const [paramDefs, setParamDefs] = useState<StrategyParamDefs['params']>([])
  const [dynamicParams, setDynamicParams] = useState<Record<string, unknown>>({})
  const [paramDefsLoading, setParamDefsLoading] = useState(false)

  const totalAddPosition = useMemo(() => {
    // 补仓总金额只计会被消费的档（1≤order≤orderCount；strategyUtils 同名函数同口径）
    return calculateAddPositionTotal(craParams.firstOrderAmount, craParams.firstOrderMultiplier, craParams.addPositions, craParams.orderCount)
  }, [craParams.firstOrderAmount, craParams.firstOrderMultiplier, craParams.addPositions, craParams.orderCount])

  useEffect(() => {
    if (!strategyType) return
    if (CRA_ONLY_TYPES.has(strategyType)) {
      setParamDefs([])
      setDynamicParams({})
      return
    }
    setParamDefsLoading(true)
    strategyApi
      .paramDefs(strategyType)
      .then((res: StrategyParamDefs) => {
        const defs = res?.params || []
        setParamDefs(defs)
        const defaults: Record<string, unknown> = {}
        defs.forEach((d) => {
          defaults[d.name] = d.default
        })
        setDynamicParams(defaults)
      })
      .catch(() => {
        setParamDefs([])
        setDynamicParams({})
      })
      .finally(() => setParamDefsLoading(false))
  }, [strategyType])

  // Reset fields when strategyType/market changes。现货有参数档案的类型：默认
  // 值之上套用档案（与 setStrategyType 联动一致）；编辑回填由页面 effect 直填
  // 在本 effect 之后执行，天然覆盖。
  useEffect(() => {
    // 编辑模式：基础信息与 CRA 参数由页面回填 effect 直填，本 effect 不得在
    // 类型/市场依赖后续变化时把名称、交易对、交易所、首单额度重置为默认值。
    if (editId) return
    const defaults = createDefaultCRAParams(market)
    const profile = market === 'spot' ? SPOT_TYPE_PROFILES[strategyType] : undefined
    setName('')
    setSymbol('BTCUSDT')
    // 支撑回踩反弹以 4h 为工作K线（策略语义锁定）；流动性热力不默认任何周期，
    // 由用户手动选择（2026-09-30 用户明确"不要默认 1h"）；其余类型开仓指标周期
    // 能推出则跟随，推不出保留当前值（不硬编码默认周期）。
    const derived = strategyType === 'support_rebound' ? '4h' : strategyType === 'liquidity_heat' ? '' : deriveTimeframeFromCRA(defaults)
    setTimeframe((prev) => derived || prev)
    setSelectedExchanges([])
    setNotifyChannels(['browser'])
    if (isGridProfile(profile)) {
      const gridProfile = profile
      setSpotGridState({ priceLower: '', priceUpper: '', gridCount: gridProfile.gridCount, perGridAmount: gridProfile.perGridAmount })
      setCraParams((prev) => withPresetIndicator({
        ...defaults,
        firstOrderAmount: gridProfile.perGridAmount,
        firstOrderMultiplier: 1,
        orderCount: gridProfile.gridCount,
        addPositions: prev.addPositions,
      }))
    } else {
      const next = profile ? { ...defaults, ...expandSpotProfile(profile) } : defaults
      // 流动性热力：默认移动止盈（档位式"涨得越多锁得越紧"，用户 2026-09-30
      // 指定），档位表在下方止盈设置区可视可编辑。
      setCraParams(withPresetIndicator(strategyType === 'liquidity_heat' ? { ...next, tpMode: 'moving' } : next))
    }
    setPresetKey(null)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [strategyType, market, presetIndicator])

  // 服务端默认参数兜底（/strategies/defaults + /strategies/contract-defaults）：
  // 创建场景每个 (market, strategyType) 组合一次性叠加；失败/缺档案时保持本地默认。
  // 编辑模式（editId）不叠加——回填值优先。
  const { data: serverDefaults } = useQuery({
    queryKey: ['strategy-server-defaults'],
    queryFn: () => strategyApi.defaults(),
    staleTime: 5 * 60 * 1000,
    retry: false,
    enabled: !editId,
  })
  const serverDefaultsAppliedFor = useRef<string | null>(null)
  useEffect(() => {
    if (editId || !serverDefaults) return
    const combo = `${market}:${strategyType}`
    if (serverDefaultsAppliedFor.current === combo) return
    serverDefaultsAppliedFor.current = combo
    setCraParams((prev) => applyServerStrategyDefaults(prev, { market, strategyType, defaults: serverDefaults }))
  }, [serverDefaults, strategyType, market, editId])

  // 工作周期跟随开仓指标周期（开仓判定节奏）；推不出时保留用户选择/记录值，
  // 不写死默认。用户手动改过的周期不被后续参数改动覆盖（lastDerivedTf 跟踪
  // 上一次推导值：仅当当前值仍等于上次推导值或为空时才跟随新推导）。
  // 支撑回踩反弹例外：工作K线是策略语义的一部分（默认 4h，创建时锁定），
  // 不随指标周期推导覆盖。流动性热力同样例外：工作周期由用户手动选择
  // （2026-09-30 用户明确"不要 15m、周期可选"，默认 1h）。
  const lastDerivedTf = useRef('')
  useEffect(() => {
    if (strategyType === 'support_rebound' || strategyType === 'liquidity_heat') return
    const derived = deriveTimeframeFromCRA(craParams)
    if (!derived) {
      lastDerivedTf.current = ''
      return
    }
    setTimeframe((prev) => (prev === '' || prev === lastDerivedTf.current ? derived : prev))
    lastDerivedTf.current = derived
  }, [craParams, strategyType])

  // 编辑回填（现货网格）：自定义键 price_lower/price_upper/grid_count/per_grid_amount
  // 优先；缺省从 CRA 键回退（first_order_amount→每格金额、order_count→格数，
  // 区间留空）。initialConfig 到达时执行一次（/create?id= 首渲染时编辑数据
  // 尚未加载，mount-only 会永远回默认、保存被 spotGridError 硬拦——M8 修复）；
  // 其余类型的回填由页面 effect 直填 craParams。依赖用网格键的内容签名
  // （原始字符串）而非 config 对象引用——内联/反复 JSON.parse 的不稳定引用
  // 不会触发重复回填，用户回填后的编辑不被覆盖。
  const initialConfig = options?.initialConfig
  const gridConfigSig = initialConfig
    ? [
        initialConfig.price_lower,
        initialConfig.price_upper,
        initialConfig.grid_count,
        initialConfig.per_grid_amount,
        initialConfig.order_count,
        initialConfig.first_order_amount,
      ].join('|')
    : ''
  const gridBackfilledFor = useRef('')
  useEffect(() => {
    if (!initialConfig || market !== 'spot') return
    if (!gridConfigSig || gridBackfilledFor.current === gridConfigSig) return
    const type = initialType ?? deriveStrategyType(market)
    if (type !== 'cra_spot') return
    gridBackfilledFor.current = gridConfigSig
    const num = (k: string) => (typeof initialConfig[k] === 'number' ? (initialConfig[k] as number) : undefined)
    setSpotGridState({
      priceLower: num('price_lower') != null ? String(num('price_lower')) : '',
      priceUpper: num('price_upper') != null ? String(num('price_upper')) : '',
      gridCount: num('grid_count') ?? num('order_count') ?? 5,
      perGridAmount: num('per_grid_amount') ?? num('first_order_amount') ?? 50,
    })
    // initialConfig 只经 gridConfigSig 消费；市场/类型兜底语义同上。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [gridConfigSig, market, initialType])

  const applyPreset = (preset: Preset) => {
    setPresetKey(preset.key)
    setCraParams((prev) => ({ ...prev, ...preset.params(market) }))
  }

  const handleSaveAsDefault = () => {
    if (!saveAsDefault) return
    strategyApi
      .createTemplate({
        name: name.trim(),
        category: market === 'spot' ? 'spot' : 'contract',
        description: `默认策略模板: ${name.trim()}`,
        default_config: {
          strategy_type: strategyType,
          symbol: symbol.trim().toUpperCase(),
          timeframe,
          leverage: market === 'spot' ? 1 : craParams.leverage,
          trade_direction: market === 'spot' ? 'long' : craParams.direction,
          config_json: JSON.stringify({
            ...craParamsToApiPayload(craParams),
            ...dynamicParams,
            selected_exchanges: selectedExchanges,
          }),
        },
      })
      .catch(() => {
        toast('error', '策略已保存，但默认模板保存失败')
      })
  }

  const handleSubmit = async () => {
    if (!name.trim()) {
      toast('error', '请输入策略名称')
      return
    }
    if (!symbol.trim()) {
      toast('error', '请输入交易对')
      return
    }
    if (market === 'contract' && (!craParams.leverage || craParams.leverage < 1)) {
      toast('error', '合约策略杠杆必须≥1')
      return
    }
    if (selectedExchanges.length === 0) {
      toast('error', '请至少选择一个交易所')
      return
    }
    // 流动性热力：工作周期由用户显式选择，无默认（避免再出现"不想要 15m"的错位）。
    if (strategyType === 'liquidity_heat' && !timeframe) {
      toast('error', '请选择工作周期')
      return
    }
    // 智能补仓壳类型同样不默认周期：开仓指标周期推不出时必须由用户选择
    if (isCRAStrategyType(strategyType) && !timeframe) {
      toast('error', '请选择工作周期')
      return
    }
    // 现货网格：区间/格数/每格金额即时校验（后端 validateSpotParams 兜底）。
    if (market === 'spot' && strategyType === 'cra_spot' && spotGridError) {
      toast('error', spotGridError)
      return
    }

    // ── P0-4 类型-参数防呆 ──
    const craType = isCRAStrategyType(strategyType)
    if (craType) {
      if (!craParams.firstOrderAmount || craParams.firstOrderAmount < 0.1) {
        toast('error', '参数与策略类型不匹配：智能补仓策略需要首单金额 ≥ 0.1')
        return
      }
      if (craParams.enableAddPosition && craParams.addPositions.length === 0) {
        toast('error', '参数与策略类型不匹配：智能补仓策略需要至少一档补仓（或关闭补仓）')
        return
      }
    }

    setIsSubmitting(true)
    try {
      const dynamicConfig = craType
        ? dynamicParams
        : Object.fromEntries(Object.entries(dynamicParams).filter(([k]) => !CRA_FEATURE_KEYS.includes(k)))
      const config: Record<string, unknown> = {
        ...(craType ? craParamsToApiPayload(craParams) : {}),
        ...dynamicConfig,
        market_type: market === 'spot' ? 'spot' : 'swap',
        position_side: craParams.direction === 'long' ? 'LONG' : craParams.direction === 'short' ? 'SHORT' : 'BOTH',
        margin_mode: marginMode,
        // L13：顶层 leverage 同步写进 config_json——执行层（applyStrategyExecConfig）
        // 读 config_json 的 leverage，此前经典合约策略 config_json 无此键、执行按
        // 默认 1× 而记录/展示是 10×。CRA 类型 craParamsToApiPayload 已含同值键，
        // 此处幂等覆盖。
        leverage: market === 'spot' ? 1 : craParams.leverage,
        selected_exchanges: selectedExchanges,
      }
      if (!craType && CRA_FEATURE_KEYS.some((k) => k in config)) {
        toast('error', '参数与策略类型不匹配：补仓/移动止盈参数仅适用于 cra_contract/cra_spot')
        return
      }
      // 现货网格：自定义键随 config 落库（编辑回填时自定义键优先还原）。
      if (market === 'spot' && strategyType === 'cra_spot') {
        config.price_lower = parseFloat(spotGrid.priceLower)
        config.price_upper = parseFloat(spotGrid.priceUpper)
        config.grid_count = spotGrid.gridCount
        config.per_grid_amount = spotGrid.perGridAmount
      }
      const payload: Record<string, unknown> = {
        name: name.trim(),
        symbol: symbol.trim().toUpperCase(),
        timeframe,
        leverage: market === 'spot' ? 1 : craParams.leverage,
        trade_direction: market === 'spot' ? 'long' : craParams.direction,
        market_type: market === 'spot' ? 'spot' : 'swap',
        margin_mode: marginMode,
        execution_mode: executionMode, // 模拟盘默认；实盘需服务端 trading.live_enabled 开启
        notification_config: { channels: notifyChannels },
        strategy_type: strategyType,
        status: 'stopped',
        config_json: JSON.stringify(config),
        category: market === 'spot' ? 'spot' : 'contract',
        coin: symbol.trim().toUpperCase().replace('USDT', '').replace('USD', ''),
        direction: market === 'spot' ? 'long' : craParams.direction,
        mode: 'signal',
        initial_capital: 0, // 初始资金入口已下线，由运行期权益统计
      }
      // 编辑模式走 update，创建走 create。
      const res = editId
        ? await strategyApi.update(editId, payload)
        : await create(payload)
      handleSaveAsDefault()
      // P1-7：后端把非 paper 值压回 paper 时提示用户。
      if (res?.forced_paper) {
        toast('warning', '已按安全默认设为模拟盘（实盘未在服务端开启）')
      }
      toast('success', editId ? `策略 "${name.trim()}" 已保存` : `策略 "${name.trim()}" 已创建`)
      onSaved()
    } catch (e: unknown) {
      toast('error', '创建失败: ' + (e instanceof Error ? e.message : String(e)))
    } finally {
      setIsSubmitting(false)
    }
  }

  return {
    market,
    strategyType,
    setStrategyType,
    typeLocked,
    presetIndicator,
    name,
    setName,
    symbol,
    setSymbol,
    timeframe,
    setTimeframe,
    selectedExchanges,
    setSelectedExchanges,
    marginMode,
    setMarginMode,
    showExchangeModal,
    setShowExchangeModal,
    configuredExchanges,
    notifyChannels,
    setNotifyChannels,
    executionMode,
    setExecutionMode,
    saveAsDefault,
    setSaveAsDefault,
    craParams,
    setCraParams,
    presetKey,
    applyPreset,
    paramDefs,
    paramDefsLoading,
    dynamicParams,
    setDynamicParams,
    totalAddPosition,
    spotGrid,
    setSpotGrid,
    spotGridError,
    isSubmitting,
    handleSubmit,
  }
}

const inputCls =
  'w-full bg-quant-bg border border-quant-border rounded-lg px-3 py-2 text-xs focus:outline-none focus:border-quant-gold'

/** 四个锚点区块（快速预设/基础信息/参数·指标与壳/消息通知），弹窗与 /create 共用。 */
export function StrategyCreateFormSections({
  form,
  showPresets = true,
}: {
  form: StrategyCreateFormState
  showPresets?: boolean
}) {
  const {
    market,
    strategyType,
    setStrategyType,
    spotGrid,
    setSpotGrid,
    spotGridError,
    name,
    setName,
    symbol,
    setSymbol,
    timeframe,
    setTimeframe,
    typeLocked,
    presetIndicator,
    selectedExchanges,
    setSelectedExchanges,
    marginMode,
    setMarginMode,
    showExchangeModal,
    setShowExchangeModal,
    configuredExchanges,
    notifyChannels,
    setNotifyChannels,
    executionMode,
    setExecutionMode,
    craParams,
    setCraParams,
    presetKey,
    applyPreset,
    paramDefs,
    paramDefsLoading,
    dynamicParams,
    setDynamicParams,
  } = form
  // L11：selected_exchanges 是全链死参数（不接下单路由）——交易所选择器下
  // 如实标注"仅记录偏好"。该说明是本表单唯一的 i18n 词条（三语），组件其余
  // 文案保持既有硬编码中文惯例。
  const { t } = useI18nSafe()

  return (
    <>
      {/* 1 快速预设 */}
      {showPresets && (
        <SectionCard title="快速预设">
          <div id="create-sec-presets" className="scroll-mt-20 -m-1 p-1">
            <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
              {STRATEGY_PRESETS.map((pr) => (
                <button
                  key={pr.key}
                  onClick={() => applyPreset(pr)}
                  type="button"
                  className={cn(
                    'relative p-3 rounded-xl border text-left transition-all',
                    presetKey === pr.key
                      ? pr.color + ' ring-1 ring-offset-1 ring-offset-quant-card'
                      : 'border-quant-border hover:border-quant-gold/30'
                  )}
                >
                  {presetKey === pr.key && (
                    <CheckCircle2 className="absolute top-2 right-2 w-3.5 h-3.5 text-quant-gold" />
                  )}
                  <div className="text-xs font-bold mb-1">{pr.label}</div>
                  <div className="text-[10px] text-muted-foreground leading-relaxed">{pr.desc}</div>
                </button>
              ))}
            </div>
          </div>
        </SectionCard>
      )}

      {/* 2 基础信息（标签在上、input 在下，两列排布；移动端单列） */}
      <SectionCard title="基础信息">
        <div id="create-sec-basic" className="scroll-mt-20 -m-1 p-1">
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            {/* 策略类型：三级选项/编辑进入时类型已锁定，只读展示，不再提供改选
                （用户 2026-09-30："策略选择进来了就不要再选择策略了"） */}
            {market === 'spot' &&
              (typeLocked ? (
                <div>
                  <label className="text-[11px] text-muted-foreground mb-1.5 block">策略类型</label>
                  <div className={cn(inputCls, 'text-foreground flex items-center justify-between')}>
                    <span>
                      {(presetIndicator &&
                        INDICATOR_STRAT_SHORTCUTS.find((s) => s.indicator === presetIndicator)?.label) ||
                        STRAT_TYPES.spot.find((t) => t.value === strategyType)?.label ||
                        strategyType}
                    </span>
                    <span className="text-[10px] text-muted-foreground">已锁定</span>
                  </div>
                </div>
              ) : (
                <div>
                  <label className="text-[11px] text-muted-foreground mb-1.5 block">策略类型</label>
                  <select
                    value={strategyType}
                    onChange={(e) => setStrategyType(e.target.value)}
                    className={inputCls}
                  >
                    {STRAT_TYPES.spot.map((t) => (
                      <option key={t.value} value={t.value}>
                        {t.label}
                      </option>
                    ))}
                  </select>
                  <div className="text-[10px] text-muted-foreground mt-1">选择类型将套用对应参数档案，可继续微调</div>
                </div>
              ))}
            {/* 策略名称 */}
            <div>
              <label className="text-[11px] text-muted-foreground mb-1.5 block">策略名称</label>
              <input
                value={name}
                onChange={(e) => setName(e.target.value)}
                className={inputCls}
                placeholder="输入策略名称"
              />
            </div>
            {/* 交易对 */}
            <div>
              <label className="text-[11px] text-muted-foreground mb-1.5 block">交易对</label>
              <input
                value={symbol}
                onChange={(e) => setSymbol(e.target.value.toUpperCase())}
                className={inputCls}
                placeholder="BTCUSDT"
              />
            </div>
            {/* 工作周期：流动性热力由用户手动选择；智能补仓壳类型跟随开仓指标
                 周期推导、推不出时由用户选择（不写死默认周期） */}
            {(strategyType === 'liquidity_heat' || isCRAStrategyType(strategyType)) && (
              <div>
                <label className="text-[11px] text-muted-foreground mb-1.5 block">工作周期</label>
                <select
                  data-testid="timeframe-select"
                  value={timeframe}
                  onChange={(e) => setTimeframe(e.target.value)}
                  className={inputCls}
                >
                  <option value="" disabled>
                    请选择工作周期
                  </option>
                  {TIMEFRAMES.map((tf) => (
                    <option key={tf} value={tf}>
                      {tf}
                    </option>
                  ))}
                </select>
                <div className="text-[10px] text-muted-foreground mt-1">
                  {strategyType === 'liquidity_heat'
                    ? '流动性池构建的工作 K 线：越小信号越多噪音越大，推荐 1h 及以上'
                    : '开仓判定按此周期 K 线收盘进行；选开仓指标周期后自动跟随，可手动改'}
                </div>
              </div>
            )}
            {/* 交易所选择 */}
            <div>
              <label className="text-[11px] text-muted-foreground mb-1.5 block">选择交易所</label>
              <button
                type="button"
                onClick={() => setShowExchangeModal(true)}
                className={cn(
                  'w-full flex items-center justify-between border rounded-lg px-3 py-2 text-xs transition-colors',
                  selectedExchanges.length > 0
                    ? 'border-quant-gold/30 bg-quant-gold/5 text-white'
                    : 'border-quant-border text-muted-foreground hover:text-foreground'
                )}
              >
                <span className="flex items-center gap-2">
                  <Globe className="w-3.5 h-3.5" />
                  {selectedExchanges.length > 0 ? selectedExchanges.join(', ') : '点击选择'}
                </span>
                {selectedExchanges.length > 0 && <span className="text-quant-gold">✓</span>}
              </button>
              <div className="text-[10px] text-muted-foreground mt-1">{t('dashboard.strategy.exchanges-pref-note')}</div>
            </div>
            {/* 保证金模式（仅合约；L12：创建不再硬编码全仓，编辑回填真实值） */}
            {market === 'contract' && (
              <div>
                <label className="text-[11px] text-muted-foreground mb-1.5 block">保证金模式</label>
                <div className="flex gap-2">
                  {(
                    [
                      { key: 'cross', label: '全仓' },
                      { key: 'isolated', label: '逐仓' },
                    ] as const
                  ).map((m) => (
                    <button
                      key={m.key}
                      type="button"
                      onClick={() => setMarginMode(m.key)}
                      className={cn(
                        'flex-1 py-2 rounded-lg text-xs border transition-colors',
                        marginMode === m.key
                          ? 'bg-quant-gold/10 border-quant-gold/20 text-quant-gold'
                          : 'border-quant-border text-muted-foreground hover:text-foreground'
                      )}
                    >
                      {m.label}
                    </button>
                  ))}
                </div>
              </div>
            )}
            {/* 交易方向（仅合约）：与参数步方向控件绑定同一状态。
                long=只做多、short=只做空、dual=双向（每循环按短期趋势选边）。 */}
            {market === 'contract' && (
              <div>
                <label className="text-[11px] text-muted-foreground mb-1.5 block">交易方向</label>
                <div className="flex gap-1 rounded-lg border border-quant-border overflow-hidden">
                  {(['long', 'short', 'dual'] as const).map((d) => (
                    <button
                      key={d}
                      type="button"
                      onClick={() => setCraParams((prev) => ({ ...prev, direction: d }))}
                      className={cn(
                        'flex-1 py-2 text-xs font-medium transition-colors',
                        craParams.direction === d
                          ? 'bg-quant-gold/10 text-quant-gold'
                          : 'text-muted-foreground hover:text-foreground'
                      )}
                    >
                      {d === 'long' ? '多' : d === 'short' ? '空' : '双向'}
                    </button>
                  ))}
                </div>
                <div className="text-[10px] text-muted-foreground mt-1">
                  双向：每个循环按 EMA20 短期趋势选边，站上只验金叉做多、跌破只验死叉做空
                </div>
              </div>
            )}
          </div>
        </div>
      </SectionCard>

      <ExchangeSelectModal
        open={showExchangeModal}
        onClose={() => setShowExchangeModal(false)}
        value={selectedExchanges}
        onChange={setSelectedExchanges}
        configuredExchanges={configuredExchanges}
      />

      {/* 3 参数 · 指标与壳 */}
      <div id="create-sec-params" className="scroll-mt-20">
        {/* 现货网格（cra_spot）：网格参数组替代 CRA 补仓数字字段（语义来源） */}
        {market === 'spot' && strategyType === 'cra_spot' && (
          <SectionCard title="网格参数">
            <div className="space-y-3">
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                <div>
                  <label className="text-[11px] text-muted-foreground mb-1.5 block">区间下限</label>
                  <input
                    type="number"
                    value={spotGrid.priceLower}
                    onChange={(e) => setSpotGrid({ priceLower: e.target.value })}
                    className={inputCls}
                    placeholder="40000"
                  />
                </div>
                <div>
                  <label className="text-[11px] text-muted-foreground mb-1.5 block">区间上限</label>
                  <input
                    type="number"
                    value={spotGrid.priceUpper}
                    onChange={(e) => setSpotGrid({ priceUpper: e.target.value })}
                    className={inputCls}
                    placeholder="50000"
                  />
                </div>
                <div>
                  <label className="text-[11px] text-muted-foreground mb-1.5 block">格数 (2-200)</label>
                  <input
                    type="number"
                    min={2}
                    max={200}
                    value={spotGrid.gridCount}
                    onChange={(e) => setSpotGrid({ gridCount: parseInt(e.target.value, 10) || 2 })}
                    className={inputCls}
                    placeholder="5"
                  />
                </div>
                <div>
                  <label className="text-[11px] text-muted-foreground mb-1.5 block">每格金额 (USDT)</label>
                  <input
                    type="number"
                    min={1}
                    value={spotGrid.perGridAmount}
                    onChange={(e) => setSpotGrid({ perGridAmount: Number(e.target.value) || 1 })}
                    className={inputCls}
                    placeholder="50"
                  />
                </div>
              </div>
              {spotGridError ? (
                <div className="text-[10px] text-quant-red">{spotGridError}</div>
              ) : (
                <div className="text-[10px] text-muted-foreground leading-relaxed">
                  价格从上限跌到下限均分 {spotGrid.gridCount} 格逐格补仓；区间与格数将自动生成逐级补仓参数（网格语义）。
                </div>
              )}
            </div>
          </SectionCard>
        )}
        {isCRAStrategyType(strategyType) ? (
          <CRAParamForm
            value={craParams}
            onChange={setCraParams}
            market={market}
            openFields={market === 'spot' && strategyType === 'cra_spot' ? 'indicator-only' : 'full'}
            hideAddPosition={market === 'spot' && strategyType === 'cra_spot'}
            strategyAddon={
              !CRA_ONLY_TYPES.has(strategyType) && (paramDefsLoading || paramDefs.length > 0)
                ? {
                    label: strategyTypeLabel(strategyType, market),
                    desc: '策略自带入场信号（不设指标门槛）',
                    paramDefs,
                    loading: paramDefsLoading,
                    values: dynamicParams,
                    onConfirm: (next) => setDynamicParams((prev) => ({ ...prev, ...next })),
                  }
                : null
            }
          />
        ) : (
          <SectionCard title="参数">
            <div className="text-xs text-muted-foreground py-4 text-center">
              当前策略类型不支持智能补仓/移动止盈参数，仅使用通用字段与动态参数
            </div>
          </SectionCard>
        )}

        {/* 动态策略参数独立卡片：仅非 CRA 表单类型需要（CRA 兼容类型的动态参数
            已内嵌进开仓指标的"已选策略"面板）。 */}
        {!isCRAStrategyType(strategyType) && !CRA_ONLY_TYPES.has(strategyType) && (paramDefsLoading || paramDefs.length > 0) && (
          <SectionCard title="动态策略参数">
            {paramDefsLoading && <div className="text-xs text-muted-foreground py-2">加载参数定义...</div>}
            {paramDefs.length > 0 && (
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
                {paramDefs.map((def) => (
                  <DynamicParamField
                    key={def.name}
                    def={def}
                    value={dynamicParams[def.name]}
                    onChange={(val) => setDynamicParams((prev) => ({ ...prev, [def.name]: val }))}
                  />
                ))}
              </div>
            )}
          </SectionCard>
        )}
      </div>

      {/* 4 执行设置：模拟盘/实盘（实盘入口 2026-10-03 按用户要求恢复，同 SpotStrategyForm） */}
      <SectionCard title="执行设置">
        <div id="create-sec-exec" className="space-y-3 scroll-mt-20 -m-1 p-1">
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <button
              type="button"
              onClick={() => setExecutionMode('paper')}
              className={cn(
                'flex items-start gap-3 p-4 rounded-xl border transition-all text-left',
                executionMode === 'paper'
                  ? 'border-quant-gold bg-quant-gold/5'
                  : 'border-quant-border hover:border-quant-gold/30'
              )}
            >
              <div
                className={cn(
                  'w-10 h-10 rounded-lg flex items-center justify-center shrink-0',
                  executionMode === 'paper' ? 'bg-quant-gold/10 text-quant-gold' : 'bg-quant-bg text-muted-foreground'
                )}
              >
                <Activity className="w-5 h-5" />
              </div>
              <div>
                <div className="text-xs font-semibold">模拟盘（默认）</div>
                <div className="text-[10px] text-muted-foreground mt-1">
                  撮合引擎模拟成交（paper），不产生真实交易所下单
                </div>
              </div>
              {executionMode === 'paper' && <CheckCircle2 className="w-4 h-4 text-quant-gold ml-auto shrink-0" />}
            </button>
            <button
              type="button"
              onClick={() => {
                if (executionMode !== 'live' && !confirm('实盘将使用真实资金下单，确认开启？')) return
                setExecutionMode('live')
              }}
              className={cn(
                'flex items-start gap-3 p-4 rounded-xl border transition-all text-left',
                executionMode === 'live'
                  ? 'border-quant-red bg-quant-red/10'
                  : 'border-quant-red/30 hover:border-quant-red/60 hover:bg-quant-red/5'
              )}
            >
              <div
                className={cn(
                  'w-10 h-10 rounded-lg flex items-center justify-center shrink-0',
                  executionMode === 'live' ? 'bg-quant-red/15 text-quant-red' : 'bg-quant-bg text-quant-red/70'
                )}
              >
                <AlertTriangle className="w-5 h-5" />
              </div>
              <div>
                <div className="text-xs font-semibold text-quant-red">实盘（真实资金）</div>
                <div className="text-[10px] text-quant-red/80 mt-1">
                  信号直连真实交易所下单；需服务端开启 trading.live_enabled，可能造成本金损失
                </div>
              </div>
              {executionMode === 'live' && <CheckCircle2 className="w-4 h-4 text-quant-red ml-auto shrink-0" />}
            </button>
          </div>
          {executionMode === 'live' && (
            <div className="px-3 py-2 rounded-lg bg-quant-red/10 border border-quant-red/30 text-[11px] text-quant-red leading-relaxed">
              实盘模式将使用真实资金下单。保存时若服务端未开启实盘开关（trading.live_enabled），请求将被拒绝并回退为模拟盘。
            </div>
          )}
        </div>
      </SectionCard>

      {/* 5 消息通知 */}
      <SectionCard title="消息通知">
        <div className="space-y-4 -m-1 p-1">
          <div>
            <div className="text-xs font-semibold mb-3">通知渠道</div>
            <div className="grid grid-cols-2 sm:grid-cols-3 gap-2">
              {[
                { key: 'browser', label: '浏览器' },
                { key: 'email', label: '邮件' },
                { key: 'telegram', label: 'Telegram' },
                { key: 'discord', label: 'Discord' },
                { key: 'webhook', label: 'Webhook' },
                { key: 'phone', label: '短信' },
              ].map((ch) => (
                <label
                  key={ch.key}
                  className="flex items-center gap-2 text-xs text-muted-foreground cursor-pointer hover:text-foreground transition-colors"
                >
                  <input
                    type="checkbox"
                    checked={notifyChannels.includes(ch.key)}
                    onChange={(e) =>
                      setNotifyChannels(
                        e.target.checked ? [...notifyChannels, ch.key] : notifyChannels.filter((c) => c !== ch.key)
                      )
                    }
                    className="rounded border-quant-border"
                  />
                  {ch.label}
                </label>
              ))}
            </div>
          </div>
        </div>
      </SectionCard>
    </>
  )
}
