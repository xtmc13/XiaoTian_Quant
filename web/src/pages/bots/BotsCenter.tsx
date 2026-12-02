import { useEffect, useMemo, useState } from 'react'
import { useLocation, useNavigate } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  LayoutGrid,
  Plus,
  Search,
  TrendingUp,
  Grid3x3,
  Layers,
  BarChart3,
  BrainCircuit,
  Bot,
  Settings2,
} from 'lucide-react'
import { cn, formatCurrency } from '@/lib/utils'
import { gridApi, strategyApi, strategyConfigApi } from '@/lib/api'
import type { GridBot, GridBotDetail, GridBotPayload, GridLegView } from '@/lib/api'
import type { StrategyItem, StrategyRuntimeResponse } from '@/types'
import { RuntimePanel } from '@/components/strategy/RuntimePanel'
import { StrategyTradeHistory } from '@/components/strategy/StrategyTradeHistory'
import { usePositionSnapshot } from '@/hooks/usePositionSnapshot'
import {
  derivePositionMetrics,
  deriveTakeProfitPlan,
  describeConsistency,
  describePriceSource,
  fmtDuration,
  fmtMoney,
  fmtPnl,
  fmtPrice,
  fmtQty,
  fmtPct,
  pnlTone,
  type PositionSnapshot,
} from '@/lib/positionMetrics'
import { STRAT_TYPES, INDICATOR_STRAT_SHORTCUTS } from '@/components/strategy/StrategyFormFields'
import type { BotItem } from '@/hooks/useBotData'
import { SectionCard } from '@/components/ui/SectionCard'
import { Button } from '@/components/ui/Button'
import { Skeleton } from '@/components/ui/Skeleton'
import { EmptyState } from '@/components/ui/EmptyState'
import { toast } from '@/lib/useToast'
import { StrategyConfigPanel } from '@/components/bots/StrategyConfigPanel'
import { BotCreateModal } from '@/components/bots/BotCreateModal'
import type { MartinConfig, WallStreetConfig } from '@/types'

/* ── 统一机器人类型 ── */
type BotKind = 'grid' | 'martin' | 'wallstreet' | 'add' | 'ai' | 'spot-strategy' | 'contract-strategy' | 'other'

interface UnifiedBot {
  id: string
  /** 数据来源：grid=网格 / bot=策略机器人 / strategy=策略实例（kind=strategy）。 */
  source: 'grid' | 'bot' | 'strategy'
  kind: BotKind
  name: string
  symbol: string
  status: string
  running: boolean
  /** 权益（有什么显示什么） */
  equity?: number
  /** 盈亏（有什么显示什么） */
  pnl?: number
  grid?: GridBot
  strategy?: StrategyItem
  botItem?: BotItem
}

// 类型 pill 配色对齐效果图：网格紫 / 补仓蓝 / 马丁绿 / 华尔街青 / AI 青。
const KIND_META: Record<BotKind, { label: string; pill: string }> = {
  grid: { label: '网格', pill: 'bg-purple-500/15 text-purple-400' },
  martin: { label: '马丁', pill: 'bg-emerald-500/15 text-emerald-400' },
  wallstreet: { label: '华尔街', pill: 'bg-teal-500/15 text-teal-400' },
  add: { label: '补仓', pill: 'bg-blue-500/15 text-blue-400' },
  ai: { label: 'AI', pill: 'bg-cyan-500/15 text-cyan-400' },
  'spot-strategy': { label: '现货策略', pill: 'bg-sky-500/15 text-sky-400' },
  'contract-strategy': { label: '合约策略', pill: 'bg-orange-500/15 text-orange-400' },
  other: { label: '机器人', pill: 'bg-quant-gold/15 text-quant-gold' },
}

/** 从 kind=bot 列表项推断统一类型：bot_type 优先，其次 category/strategy_type。 */
function inferKind(s: StrategyItem): BotKind {
  const raw = (
    (s as StrategyItem & { bot_type?: string }).bot_type ||
    ((s.trading_config as Record<string, unknown> | undefined)?.bot_type as string) ||
    ''
  ).toLowerCase()
  const cat = (s.category || '').toLowerCase()
  const stype = (s.strategy_type || '').toLowerCase()
  if (raw === 'grid' || stype.includes('grid')) return 'grid'
  if (raw === 'martin_trend' || raw === 'martin' || cat === 'martin' || stype === 'martin') return 'martin'
  if (raw === 'wallstreet' || cat === 'wallstreet' || stype === 'wallstreet') return 'wallstreet'
  if (raw === 'ai' || stype.startsWith('ai_')) return 'ai'
  if (raw === 'dca' || raw === 'cra_contract' || raw === 'cra_spot' || stype.startsWith('cra')) return 'add'
  return 'other'
}

function isRunningStatus(status?: string, isRunning?: boolean): boolean {
  return status === 'running' || isRunning === true
}

/** kind=strategy 来源（策略实例）的类型映射：现货/合约。 */
function inferStrategyKind(s: StrategyItem): BotKind {
  const stype = (s.strategy_type || '').toLowerCase()
  if (stype === 'cra_spot' || s.market_type === 'spot') return 'spot-strategy'
  return 'contract-strategy'
}

/* ── 网格创建表单（沿用 BotsGrid 的 GridBotForm 逻辑） ── */
type GridMode = 'long' | 'short' | 'neutral'

const GRID_MODE_META: Record<GridMode, { label: string; desc: string }> = {
  long: { label: '做多网格（现货）', desc: '低位买入高位卖出，持有现货多头' },
  short: { label: '做空网格（合约）', desc: '合约空头网格，高位开空低位平空' },
  neutral: { label: '中性对冲（合约双腿）', desc: '多头腿+空头腿同时跑网格，整体净头寸可控' },
}

function GridCreateForm({ onDone }: { onDone: () => void }) {
  const queryClient = useQueryClient()
  const [name, setName] = useState('')
  const [symbol, setSymbol] = useState('BTCUSDT')
  const [lowerPrice, setLowerPrice] = useState('')
  const [upperPrice, setUpperPrice] = useState('')
  const [gridCount, setGridCount] = useState('20')
  const [investment, setInvestment] = useState('')
  const [feeRate, setFeeRate] = useState('0.001')
  const [mode, setMode] = useState<GridMode>('long')
  const [exchange, setExchange] = useState('paper')
  const [leverage, setLeverage] = useState('5')
  const [marginMode, setMarginMode] = useState<'cross' | 'isolated'>('cross')
  const isContractMode = mode !== 'long'

  const createMutation = useMutation({
    mutationFn: (payload: GridBotPayload) => gridApi.create(payload),
    onSuccess: async (bot) => {
      await queryClient.invalidateQueries({ queryKey: ['grid-bots'] })
      toast('success', '网格机器人创建成功')
      onDone()
      setName('')
      setLowerPrice('')
      setUpperPrice('')
      setInvestment('')
      void bot
    },
    onError: (e) => toast('error', e instanceof Error ? e.message : '创建失败'),
  })

  const inputCls =
    'w-full bg-quant-bg border border-quant-border rounded-lg px-3 py-2 text-xs focus:outline-none focus:border-quant-gold'

  const handleSubmit = () => {
    const lower = parseFloat(lowerPrice)
    const upper = parseFloat(upperPrice)
    const grids = parseInt(gridCount, 10)
    const amount = parseFloat(investment)
    const fee = parseFloat(feeRate)
    if (!name.trim()) return toast('warning', '请填写机器人名称')
    if (!symbol.trim()) return toast('warning', '请填写交易对')
    if (!isFinite(lower) || !isFinite(upper) || lower <= 0 || upper <= 0 || lower >= upper)
      return toast('warning', '区间下限必须小于上限且均为正数')
    if (!isFinite(grids) || grids < 2 || grids > 200) return toast('warning', '网格数必须在 2-200 之间')
    if (!isFinite(amount) || amount <= 0) return toast('warning', '投入金额必须大于 0')
    if (!isFinite(fee) || fee < 0) return toast('warning', '费率不能为负数')
    const payload: GridBotPayload = {
      name: name.trim(),
      symbol: symbol.trim().toUpperCase(),
      lower_price: lower,
      upper_price: upper,
      grid_count: grids,
      investment: amount,
      fee_rate: fee,
      mode,
    }
    if (isContractMode) {
      const lev = parseFloat(leverage)
      if (!isFinite(lev) || lev < 1 || lev > 125) return toast('warning', '杠杆必须在 1-125 之间')
      payload.exchange = exchange.trim() || 'paper'
      payload.leverage = lev
      payload.margin_mode = marginMode
    }
    createMutation.mutate(payload)
  }

  return (
    <div className="space-y-3">
      <div>
        <label className="text-[11px] text-muted-foreground mb-1 block">名称</label>
        <input value={name} onChange={(e) => setName(e.target.value)} className={inputCls} placeholder="例如：BTC 震荡网格" />
      </div>
      <div>
        <label className="text-[11px] text-muted-foreground mb-1 block">网格模式</label>
        <div className="grid grid-cols-1 sm:grid-cols-3 gap-2">
          {(Object.keys(GRID_MODE_META) as GridMode[]).map((m) => (
            <button
              key={m}
              type="button"
              onClick={() => setMode(m)}
              className={cn(
                'px-2 py-2 rounded-lg border text-left transition-colors',
                mode === m
                  ? 'border-quant-gold/50 bg-quant-gold/10 text-foreground'
                  : 'border-quant-border text-muted-foreground hover:border-quant-gold/20'
              )}
            >
              <div className="text-[11px] font-semibold">{GRID_MODE_META[m].label}</div>
              <div className="text-[10px] mt-0.5 leading-snug opacity-80">{GRID_MODE_META[m].desc}</div>
            </button>
          ))}
        </div>
      </div>
      <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
        <div>
          <label className="text-[11px] text-muted-foreground mb-1 block">交易对</label>
          <input
            value={symbol}
            onChange={(e) => setSymbol(e.target.value.toUpperCase())}
            className={inputCls}
            placeholder="BTCUSDT"
          />
        </div>
        <div>
          <label className="text-[11px] text-muted-foreground mb-1 block">网格数 (2-200)</label>
          <input type="number" value={gridCount} onChange={(e) => setGridCount(e.target.value)} className={inputCls} />
        </div>
        <div>
          <label className="text-[11px] text-muted-foreground mb-1 block">区间下限</label>
          <input type="number" value={lowerPrice} onChange={(e) => setLowerPrice(e.target.value)} className={inputCls} />
        </div>
        <div>
          <label className="text-[11px] text-muted-foreground mb-1 block">区间上限</label>
          <input type="number" value={upperPrice} onChange={(e) => setUpperPrice(e.target.value)} className={inputCls} />
        </div>
        <div>
          <label className="text-[11px] text-muted-foreground mb-1 block">投入金额 (USDT)</label>
          <input type="number" value={investment} onChange={(e) => setInvestment(e.target.value)} className={inputCls} />
        </div>
        <div>
          <label className="text-[11px] text-muted-foreground mb-1 block">费率（默认 0.001）</label>
          <input type="number" value={feeRate} onChange={(e) => setFeeRate(e.target.value)} className={inputCls} />
        </div>
        {isContractMode && (
          <>
            <div>
              <label className="text-[11px] text-muted-foreground mb-1 block">交易所（paper=模拟盘）</label>
              <input value={exchange} onChange={(e) => setExchange(e.target.value)} className={inputCls} placeholder="paper" />
            </div>
            <div>
              <label className="text-[11px] text-muted-foreground mb-1 block">杠杆 (1-125)</label>
              <input type="number" value={leverage} onChange={(e) => setLeverage(e.target.value)} className={inputCls} />
            </div>
            <div>
              <label className="text-[11px] text-muted-foreground mb-1 block">保证金模式</label>
              <select value={marginMode} onChange={(e) => setMarginMode(e.target.value as 'cross' | 'isolated')} className={inputCls}>
                <option value="cross">全仓 cross</option>
                <option value="isolated">逐仓 isolated</option>
              </select>
            </div>
          </>
        )}
      </div>
      <div className="flex items-center gap-2 pt-1">
        <Button variant="primary" className="flex-1" isLoading={createMutation.isPending} onClick={handleSubmit}>
          创建网格机器人
        </Button>
      </div>
    </div>
  )
}

/* ── 马丁/华尔街表单（复用 StrategyConfigPanel + strategyConfigApi） ── */
function MartinWallstreetForm({
  strategyType,
  onDone,
}: {
  strategyType: 'martin' | 'wallstreet'
  onDone: () => void
}) {
  const queryClient = useQueryClient()
  const createMutation = useMutation({
    mutationFn: (config: MartinConfig | WallStreetConfig) =>
      config.strategy_type === 'martin' ? strategyConfigApi.createMartin(config) : strategyConfigApi.createWallStreet(config),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: ['strategies'] })
      toast('success', strategyType === 'martin' ? '马丁机器人创建成功' : '华尔街机器人创建成功')
      onDone()
    },
    onError: (e) => toast('error', e instanceof Error ? e.message : '创建失败'),
  })

  return (
    <StrategyConfigPanel
      initialData={{ strategy_type: strategyType }}
      onSubmit={(config) => createMutation.mutate(config)}
      onCancel={onDone}
      isLoading={createMutation.isPending}
    />
  )
}

/* ── 新建机器人：三级选项（2026-09-30 用户要求的跳转结构）────────
 * 第 1 级：现货策略 / 合约策略 / AI 机器人 / AI 自定义机器人
 * 第 2 级：对应市场的具体策略类型列表（STRAT_TYPES 驱动，与后端 param-defs 对齐）
 * 选中后跳 /create?market=xx&type=xx 直达对应表单。 */
const LEVEL1_TEMPLATES: {
  key: 'spot' | 'contract' | 'ai' | 'custom'
  title: string
  desc: string
  icon: React.ReactNode
}[] = [
  { key: 'spot', title: '现货策略', desc: '现货网格 / 马丁 / 支撑回踩 / EMA·MACD 等指标策略 等', icon: <TrendingUp className="w-5 h-5" /> },
  { key: 'contract', title: '合约策略', desc: '合约网格 / 高频 / 首尾套利 / EMA·MACD 等指标策略', icon: <BarChart3 className="w-5 h-5" /> },
  { key: 'ai', title: 'AI 机器人', desc: 'AI 生成的策略机器人实例库', icon: <BrainCircuit className="w-5 h-5" /> },
  { key: 'custom', title: 'AI 自定义机器人', desc: '用自然语言描述策略，AI 生成参数', icon: <Bot className="w-5 h-5" /> },
]

/* ── 统一卡片（紧凑四行小卡，对齐效果图屏幕1） ── */
function UnifiedBotCard({
  bot,
  actionLoadingId,
  selected,
  onToggleSelect,
  onStart,
  onStop,
  onDelete,
  onEdit,
  onDetail,
}: {
  bot: UnifiedBot
  actionLoadingId: string | null
  selected: boolean
  onToggleSelect: (id: string) => void
  onStart: (bot: UnifiedBot) => void
  onStop: (bot: UnifiedBot) => void
  onDelete: (bot: UnifiedBot) => void
  onEdit?: (bot: UnifiedBot) => void
  /** 策略实例「详情」：RuntimePanel 弹层。 */
  onDetail?: (bot: UnifiedBot) => void
}) {
  const meta = KIND_META[bot.kind]
  const isLoading = actionLoadingId === bot.id
  const isLive = bot.strategy?.execution_mode === 'live' || bot.strategy?.mode === 'live'
  // 行2：类型 pill + 标的 · 周期 · 杠杆（网格显示模式与格数）。
  const timeframe = bot.strategy?.timeframe
  const leverage = bot.strategy?.leverage
  const gridMode = bot.grid?.mode && bot.grid.mode !== 'long' ? bot.grid.mode : null
  const metaLine = [
    bot.symbol || '-',
    bot.kind === 'grid' && bot.grid
      ? `${gridMode === 'neutral' ? '中性' : gridMode === 'short' ? '做空' : ''}${bot.grid.grid_count}格`
      : (timeframe || null),
    leverage && leverage > 1 ? `${leverage}x` : null,
  ]
    .filter(Boolean)
    .join(' · ')

  const btnCls =
    'flex-1 py-1 rounded bg-quant-bg border border-quant-border text-[11px] text-muted-foreground hover:text-foreground hover:border-quant-gold/30 transition-colors disabled:opacity-50'

  const openDetail = () => {
    if (bot.source === 'strategy' || bot.kind === 'grid') onDetail?.(bot)
    else onEdit?.(bot)
  }

  return (
    <div
      onClick={() => onToggleSelect(bot.id)}
      className={cn(
        'bg-quant-card border rounded-xl p-3 transition-all cursor-pointer',
        selected ? 'border-quant-gold/60' : 'border-quant-border hover:border-quant-gold/20',
        !bot.running && !selected && 'opacity-80'
      )}
    >
      {/* 行1：名称 + 实盘/模拟盘徽标 */}
      <div className="flex items-center justify-between gap-2">
        <span className="font-bold text-xs text-foreground truncate min-w-0">{bot.name || '未命名'}</span>
        {isLive ? (
          <span className="px-1.5 py-0.5 rounded bg-quant-red/15 text-quant-red border border-quant-red/40 text-[10px] font-semibold shrink-0">
            实盘
          </span>
        ) : (
          <span className="px-1.5 py-0.5 rounded bg-quant-gold/15 text-quant-gold border border-quant-gold/40 text-[10px] shrink-0">
            模拟盘
          </span>
        )}
      </div>

      {/* 行2：类型 pill + 标的 · 周期 · 杠杆 */}
      <div className="text-muted-foreground mt-1 flex items-center gap-1.5 text-[10px] min-w-0">
        <span className={cn('px-1 py-0.5 rounded shrink-0', meta.pill)}>{meta.label}</span>
        <span className="truncate">{metaLine}</span>
      </div>

      {/* 行3：盈亏大字 + 状态 */}
      <div className="flex items-center justify-between mt-2">
        <span className={cn('text-sm font-bold', bot.pnl == null ? 'text-muted-foreground' : bot.pnl >= 0 ? 'text-quant-green' : 'text-quant-red')}>
          {bot.pnl == null ? '--' : `${bot.pnl >= 0 ? '+' : ''}${formatCurrency(bot.pnl)}`}
        </span>
        <span className={cn('text-[10px]', bot.running ? 'text-quant-green' : 'text-muted-foreground')}>
          {bot.running ? '● 运行中' : '○ 已停止'}
        </span>
      </div>

      {/* 行4：详情 + 启停 + 删除 */}
      <div className="flex gap-1 mt-2" onClick={(e) => e.stopPropagation()}>
        <button className={btnCls} onClick={openDetail}>
          详情
        </button>
        <button className={btnCls} disabled={isLoading} onClick={() => (bot.running ? onStop(bot) : onStart(bot))}>
          {bot.running ? '停止' : '启动'}
        </button>
        <button className={btnCls} onClick={() => onDelete(bot)}>
          删除
        </button>
      </div>
    </div>
  )
}

/* ── 编辑马丁/华尔街（StrategyConfigPanel + update api） ── */
function EditStrategyBotModal({ bot, onDone }: { bot: UnifiedBot; onDone: () => void }) {
  const queryClient = useQueryClient()
  const strategyType = bot.kind === 'wallstreet' ? 'wallstreet' : 'martin'
  const tc = (bot.botItem?.trading_config || {}) as Record<string, unknown>

  const updateMutation = useMutation({
    mutationFn: (config: MartinConfig | WallStreetConfig) =>
      config.strategy_type === 'martin'
        ? strategyConfigApi.updateMartin(bot.id, config)
        : strategyConfigApi.updateWallStreet(bot.id, config),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: ['strategies'] })
      toast('success', '机器人已更新')
      onDone()
    },
    onError: (e) => toast('error', e instanceof Error ? e.message : '更新失败'),
  })

  return (
    <StrategyConfigPanel
      initialData={{
        strategy_type: strategyType,
        name: bot.name,
        symbol: bot.symbol || (tc.symbol as string) || 'BTCUSDT',
        leverage: (tc.leverage as number) || 10,
        first_order_amount: (tc.first_order_amount as number) || 100,
        order_count: (tc.order_count as number) || 7,
        add_position_spread: (tc.add_position_spread as number) || 3.5,
        add_position_callback: (tc.add_position_callback as number) || 0.1,
        take_profit_ratio: (tc.take_profit_ratio as number) || 1.3,
        profit_callback: (tc.profit_callback as number) || 0.1,
        max_layers: (tc.max_layers as number) || 0,
        max_total_budget: (tc.max_total_budget as number) || 0,
      }}
      onSubmit={(config) => updateMutation.mutate(config)}
      onCancel={onDone}
      isLoading={updateMutation.isPending}
    />
  )
}

/* ── 网格详情：模式 / 净头寸 / 双腿格子状态与盈亏（A1.3） ── */
const GRID_LEG_META: Record<string, { label: string; cls: string }> = {
  long: { label: '多头腿', cls: 'text-quant-green' },
  short: { label: '空头腿', cls: 'text-quant-red' },
}

function GridLegCard({ leg, price }: { leg: GridLegView; price?: number }) {
  const meta = GRID_LEG_META[leg.leg] ?? { label: leg.leg, cls: 'text-foreground' }
  return (
    <div className="rounded-lg border border-quant-border bg-quant-bg p-3">
      <div className="flex items-center justify-between">
        <span className={cn('text-xs font-bold', meta.cls)}>{meta.label}</span>
        <span className="text-[10px] text-muted-foreground">挂单 {leg.open_orders}</span>
      </div>
      <div className="grid grid-cols-2 gap-2 mt-2 text-[11px]">
        <div>
          <div className="text-[10px] text-muted-foreground">净持仓 (base)</div>
          <div className="font-mono">{leg.base_qty.toFixed(6)}</div>
        </div>
        <div>
          <div className="text-[10px] text-muted-foreground">保证金/余额 (quote)</div>
          <div className="font-mono">{formatCurrency(leg.quote_balance)}</div>
        </div>
        <div>
          <div className="text-[10px] text-muted-foreground">已实现盈亏</div>
          <div className={cn('font-mono', leg.realized_pnl >= 0 ? 'text-quant-green' : 'text-quant-red')}>
            {leg.realized_pnl >= 0 ? '+' : ''}
            {formatCurrency(leg.realized_pnl)}
          </div>
        </div>
        <div>
          <div className="text-[10px] text-muted-foreground">总盈亏{price ? '' : ' (参考价 0)'}</div>
          <div className={cn('font-mono', leg.total_pnl >= 0 ? 'text-quant-green' : 'text-quant-red')}>
            {leg.total_pnl >= 0 ? '+' : ''}
            {formatCurrency(leg.total_pnl)}
          </div>
        </div>
      </div>
      {leg.orders.length > 0 && (
        <div className="mt-2 max-h-28 overflow-y-auto space-y-0.5">
          {leg.orders.map((o) => (
            <div key={o.level} className="flex justify-between text-[10px] font-mono text-muted-foreground">
              <span className={o.side === 'BUY' ? 'text-quant-green' : 'text-quant-red'}>{o.side}</span>
              <span>
                @{o.price} × {o.qty > 0 ? o.qty.toFixed(6) : '市价量'}
              </span>
            </div>
          ))}
        </div>
      )}
    </div>
  )
}

function GridDetailModal({ bot, onClose }: { bot: UnifiedBot; onClose: () => void }) {
  const { data, isLoading } = useQuery({
    queryKey: ['grid-bot', bot.id],
    queryFn: () => gridApi.get(bot.id),
    refetchInterval: 5000,
  })
  const d = data as GridBotDetail | undefined
  const legs = d?.legs ?? []
  const multiLeg = legs.length > 1
  return (
    <ModalShell title={bot.name} subtitle="网格运行状态" onClose={onClose}>
      {isLoading || !d ? (
        <Skeleton className="h-40 rounded-xl" />
      ) : (
        <div className="space-y-4">
          <div className="grid grid-cols-2 sm:grid-cols-4 gap-2">
            {[
              { label: '模式', value: d.mode === 'neutral' ? '中性对冲' : d.mode === 'short' ? '做空网格' : '做多网格' },
              {
                label: '区间/格数',
                value: `${d.lower_price} - ${d.upper_price} / ${d.grid_count}格`,
              },
              { label: '已实现盈亏', value: `${d.realized_pnl >= 0 ? '+' : ''}${formatCurrency(d.realized_pnl)}`, color: d.realized_pnl >= 0 ? 'text-quant-green' : 'text-quant-red' },
              {
                label: '净头寸',
                value: d.net_position != null ? d.net_position.toFixed(6) : '-',
                color: (d.net_position ?? 0) > 0 ? 'text-quant-green' : (d.net_position ?? 0) < 0 ? 'text-quant-red' : undefined,
              },
            ].map((k) => (
              <div key={k.label} className="p-3 rounded-lg bg-quant-bg border border-quant-border">
                <div className="text-[10px] text-muted-foreground">{k.label}</div>
                <div className={cn('text-sm font-bold font-mono', k.color || 'text-foreground')}>{k.value}</div>
              </div>
            ))}
          </div>
          {(d.leverage ?? 1) > 1 && (
            <div className="text-[10px] text-muted-foreground">
              合约参数：杠杆 {d.leverage}x · {d.margin_mode === 'isolated' ? '逐仓' : '全仓'} · 交易所 {d.exchange || 'paper'}
            </div>
          )}
          {multiLeg ? (
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
              {legs.map((leg) => (
                <GridLegCard key={leg.leg} leg={leg} price={d.price} />
              ))}
            </div>
          ) : (
            <div className="space-y-3">
              {legs.length === 1 && <GridLegCard leg={legs[0]} price={d.price} />}
              {d.trades.slice(0, 10).map((tr) => (
                <div key={tr.id} className="flex justify-between text-[11px] font-mono text-muted-foreground">
                  <span className={tr.side === 'BUY' ? 'text-quant-green' : 'text-quant-red'}>{tr.side}</span>
                  <span>
                    #{tr.level_index} @ {tr.price} × {tr.quantity.toFixed(6)}
                  </span>
                  <span className={tr.pnl >= 0 ? 'text-quant-green' : 'text-quant-red'}>
                    {tr.pnl !== 0 ? `${tr.pnl >= 0 ? '+' : ''}${formatCurrency(tr.pnl)}` : '-'}
                  </span>
                </div>
              ))}
            </div>
          )}
          {multiLeg && d.trades.length > 0 && (
            <div>
              <div className="text-[10px] text-muted-foreground mb-1">最近成交（腿）</div>
              <div className="max-h-32 overflow-y-auto space-y-0.5">
                {d.trades.slice(0, 20).map((tr) => (
                  <div key={tr.id} className="flex justify-between text-[10px] font-mono text-muted-foreground">
                    <span className={tr.leg === 'short' ? 'text-quant-red' : 'text-quant-green'}>
                      {tr.leg === 'short' ? '空' : '多'}
                    </span>
                    <span className={tr.side === 'BUY' ? 'text-quant-green' : 'text-quant-red'}>{tr.side}</span>
                    <span>
                      #{tr.level_index} @ {tr.price} × {tr.quantity.toFixed(6)}
                    </span>
                    <span className={tr.pnl >= 0 ? 'text-quant-green' : 'text-quant-red'}>
                      {tr.pnl !== 0 ? `${tr.pnl >= 0 ? '+' : ''}${formatCurrency(tr.pnl)}` : '-'}
                    </span>
                  </div>
                ))}
              </div>
            </div>
          )}
        </div>
      )}
    </ModalShell>
  )
}

/* ════════════ 机器人中心 ════════════ */
type TypeFilter = 'all' | BotKind

export function BotsCenter() {
  const location = useLocation()
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const [typeFilter, setTypeFilter] = useState<TypeFilter>(
    (location.state as { type?: TypeFilter } | null)?.type ?? 'all'
  )
  // 内联统计 pill 筛选/排序（可点击）。机器人中心 = 唯一管理页：网格/马丁/华尔街/AI/现货/合约策略统一卡片。
  const [botStatusFilter, setBotStatusFilter] = useState<'all' | 'running' | 'stopped'>('all')
  const [botSort, setBotSort] = useState<{ key: 'equity' | 'pnl'; dir: 'desc' | 'asc' } | null>(null)
  const [actionLoadingId, setActionLoadingId] = useState<string | null>(null)
  // 工具条搜索（名称/标的）。
  const [search, setSearch] = useState('')
  // [+ 新建] 三卡选择层：现货/合约策略 → /create；机器人 → 模板向导。
  // 新建向导：'menu'=模板选择，其余为对应模板表单（智能补仓 CRA 归策略侧，不在此）
  const [wizard, setWizard] = useState<'menu' | 'spot' | 'contract' | 'ai' | 'custom' | null>(null)
  const [editingBot, setEditingBot] = useState<UnifiedBot | null>(null)
  // 策略实例「详情」：RuntimePanel 弹层（5s 轮询，复用策略管理页运行面板）。
  const [detailBot, setDetailBot] = useState<UnifiedBot | null>(null)
  // 资金汇总卡与运行面板共用同一份持仓快照，避免两路数据各自轮询造成时点错位。
  const detailSnapshot = usePositionSnapshot(detailBot?.strategy ?? null)
  // 网格「详情」：双腿运行状态弹层（A1.3）。
  const [gridDetailBot, setGridDetailBot] = useState<UnifiedBot | null>(null)
  // 多选批量操作：选中卡片 id 集合。
  const [selectedIds, setSelectedIds] = useState<Set<string>>(new Set())

  /* 数据三源合并：网格 + kind=bot 机器人 + kind=strategy 策略实例 */
  const { data: gridBots = [], isLoading: gridLoading } = useQuery({
    queryKey: ['grid-bots'],
    queryFn: gridApi.list,
    refetchInterval: 8000,
  })
  const { data: strategyBots = [], isLoading: strategyLoading } = useQuery({
    queryKey: ['strategies', 'bot'],
    queryFn: () => strategyApi.list({ kind: 'bot' }),
    refetchInterval: 5000,
  })
  // 策略实例（kind=strategy：现货/合约策略统一在此管理，创建出来即实例）。
  const { data: strategyItems = [], isLoading: strategyItemsLoading } = useQuery({
    queryKey: ['strategies', 'strategy'],
    queryFn: () => strategyApi.list({ kind: 'strategy' }),
    refetchInterval: 5000,
  })

  const unified: UnifiedBot[] = useMemo(() => {
    const fromGrid: UnifiedBot[] = gridBots.map((g: GridBot) => ({
      id: String(g.id),
      source: 'grid',
      kind: 'grid',
      name: g.name,
      symbol: g.symbol,
      status: g.status,
      running: isRunningStatus(g.status, g.is_running),
      equity: g.initial_equity > 0 ? g.initial_equity + g.realized_pnl : g.investment,
      pnl: g.realized_pnl,
      grid: g,
    }))
    const fromStrategy: UnifiedBot[] = strategyBots.map((s: StrategyItem) => {
      const bi: BotItem = s as unknown as BotItem
      const tc = (s.trading_config || {}) as Record<string, unknown>
      return {
        id: String(s.id),
        source: 'bot',
        kind: inferKind(s),
        name: s.strategy_name || s.name,
        symbol: s.symbol || (tc.symbol as string) || '',
        status: s.status,
        running: isRunningStatus(s.status),
        equity: (s.initial_capital as number) || (tc.initial_capital as number) || undefined,
        pnl: (s.total_pnl as number) ?? (bi.unrealized_pnl as number) ?? undefined,
        strategy: s,
        botItem: bi,
      }
    })
    const fromStrategyItems: UnifiedBot[] = strategyItems.map((s: StrategyItem) => {
      const tc = (s.trading_config || {}) as Record<string, unknown>
      return {
        id: String(s.id),
        source: 'strategy',
        kind: inferStrategyKind(s),
        name: s.name,
        symbol: s.symbol || (tc.symbol as string) || '',
        status: s.status,
        running: isRunningStatus(s.status),
        equity: (s.initial_capital as number) || (tc.initial_capital as number) || undefined,
        pnl: (s.total_pnl as number) ?? undefined,
        strategy: s,
      }
    })
    return [...fromGrid, ...fromStrategy, ...fromStrategyItems]
  }, [gridBots, strategyBots, strategyItems])

  const filtered = useMemo(() => {
    let list = typeFilter === 'all' ? unified : unified.filter((b) => b.kind === typeFilter)
    const q = search.trim().toLowerCase()
    if (q) {
      list = list.filter((b) => b.name.toLowerCase().includes(q) || (b.symbol || '').toLowerCase().includes(q))
    }
    if (botStatusFilter !== 'all') {
      list = list.filter((b) => (botStatusFilter === 'running' ? b.running : !b.running))
    }
    if (botSort) {
      list = [...list].sort((a, b) => {
        const av = botSort.key === 'equity' ? a.equity || 0 : a.pnl || 0
        const bv = botSort.key === 'equity' ? b.equity || 0 : b.pnl || 0
        const diff = av - bv
        return botSort.dir === 'desc' ? -diff : diff
      })
    }
    return list
  }, [unified, typeFilter, botStatusFilter, botSort, search])

  // /bots?bot=<id> 深链：策略管理页状态徽标直达详情弹层；消费后清参（刷新不再弹）。
  // unified 每 5-8s 轮询重建，清参后本 effect 即变 no-op。
  useEffect(() => {
    const target = new URLSearchParams(location.search).get('bot')
    if (!target || unified.length === 0) return
    const bot = unified.find((b) => b.id === target)
    if (bot) {
      if (bot.kind === 'grid') setGridDetailBot(bot)
      else setDetailBot(bot)
    }
    navigate('/bots', { replace: true })
  }, [location.search, unified, navigate])

  const running = unified.filter((b) => b.running).length
  const totalEquity = unified.reduce((sum, b) => sum + (b.equity || 0), 0)
  const totalPnl = unified.reduce((sum, b) => sum + (b.pnl || 0), 0)

  const countOf = (k: TypeFilter) => (k === 'all' ? unified.length : unified.filter((b) => b.kind === k).length)

  const runAction = async (bot: UnifiedBot, action: () => Promise<unknown>, okMsg: string, errMsg: string) => {
    setActionLoadingId(bot.id)
    try {
      await action()
      toast('success', okMsg)
      if (bot.kind === 'grid') await queryClient.invalidateQueries({ queryKey: ['grid-bots'] })
      else await queryClient.invalidateQueries({ queryKey: ['strategies'] })
    } catch (e) {
      toast('error', `${errMsg}: ${e instanceof Error ? e.message : String(e)}`)
    } finally {
      setActionLoadingId(null)
    }
  }

  const handleStart = (bot: UnifiedBot) =>
    runAction(
      bot,
      () => (bot.kind === 'grid' ? gridApi.start(bot.id) : strategyApi.start(bot.id)),
      '已启动',
      '启动失败'
    )
  const handleStop = (bot: UnifiedBot) =>
    runAction(
      bot,
      () => (bot.kind === 'grid' ? gridApi.stop(bot.id) : strategyApi.stop(bot.id)),
      '已停止',
      '停止失败'
    )
  const handleDelete = async (bot: UnifiedBot) => {
    if (!confirm(`确定删除机器人 "${bot.name}"？`)) return
    await runAction(
      bot,
      () => (bot.kind === 'grid' ? gridApi.remove(bot.id) : strategyApi.delete(bot.id)),
      '已删除',
      '删除失败'
    )
    if (editingBot?.id === bot.id) setEditingBot(null)
  }

  /* ── 多选批量操作 ── */
  const toggleSelect = (id: string) => {
    setSelectedIds((prev) => {
      const next = new Set(prev)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
  }
  const selectedBots = unified.filter((b) => selectedIds.has(b.id))
  const allFilteredSelected = filtered.length > 0 && filtered.every((b) => selectedIds.has(b.id))
  const toggleSelectAll = () => {
    setSelectedIds((prev) => {
      const next = new Set(prev)
      if (allFilteredSelected) filtered.forEach((b) => next.delete(b.id))
      else filtered.forEach((b) => next.add(b.id))
      return next
    })
  }
  const batchAction = async (kind: 'start' | 'stop' | 'delete') => {
    const targets = selectedBots
    if (targets.length === 0) return
    if (kind === 'delete' && !confirm(`确定删除选中的 ${targets.length} 个机器人？`)) return
    let ok = 0
    let fail = 0
    for (const bot of targets) {
      try {
        if (kind === 'start') await (bot.kind === 'grid' ? gridApi.start(bot.id) : strategyApi.start(bot.id))
        else if (kind === 'stop') await (bot.kind === 'grid' ? gridApi.stop(bot.id) : strategyApi.stop(bot.id))
        else await (bot.kind === 'grid' ? gridApi.remove(bot.id) : strategyApi.delete(bot.id))
        ok++
      } catch {
        fail++
      }
    }
    await queryClient.invalidateQueries({ queryKey: ['grid-bots'] })
    await queryClient.invalidateQueries({ queryKey: ['strategies'] })
    const label = kind === 'start' ? '启动' : kind === 'stop' ? '停止' : '删除'
    toast(fail === 0 ? 'success' : 'warning', `${label}完成：成功 ${ok}${fail ? `，失败 ${fail}` : ''}`)
    setSelectedIds(new Set())
  }

  const isLoading = gridLoading || strategyLoading || strategyItemsLoading

  const FILTER_OPTIONS: { key: TypeFilter; label: string }[] = [
    { key: 'all', label: '全部' },
    { key: 'grid', label: '网格' },
    { key: 'martin', label: '马丁' },
    { key: 'wallstreet', label: '华尔街' },
    { key: 'add', label: '补仓' },
    { key: 'ai', label: 'AI' },
    { key: 'spot-strategy', label: '现货策略' },
    { key: 'contract-strategy', label: '合约策略' },
  ]

  return (
    <div className="h-full overflow-y-auto p-5">
      <div className="mx-auto max-w-[1600px] space-y-5">
        {/* 工具条：标题 + 搜索 + 内联统计 pill（可点筛选/排序）+ 新建 */}
        <div className="flex items-center gap-3 bg-quant-card border border-quant-border rounded-xl px-4 py-2 flex-wrap">
          <span className="font-bold text-sm flex items-center gap-1.5">
            <LayoutGrid className="w-4 h-4 text-quant-gold" /> 机器人中心
          </span>
          <div className="relative flex-1 min-w-[140px] max-w-xs">
            <Search className="absolute left-2.5 top-1/2 -translate-y-1/2 w-3.5 h-3.5 text-muted-foreground" />
            <input
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              placeholder="搜索名称 / 标的"
              className="w-full bg-quant-bg border border-quant-border rounded-lg pl-8 pr-3 py-1.5 text-xs focus:outline-none focus:border-quant-gold"
            />
          </div>
          {/* 内联统计（可点，但不占整行） */}
          <div className="flex items-center gap-1 text-[11px] flex-wrap">
            <button
              onClick={() => setBotStatusFilter((prev) => (prev === 'running' ? 'all' : 'running'))}
              className={cn(
                'px-2 py-1 rounded transition-colors',
                botStatusFilter === 'running'
                  ? 'bg-quant-green/10 text-quant-green border border-quant-green/30 font-semibold'
                  : 'text-muted-foreground hover:text-foreground'
              )}
            >
              运行 {running}
            </button>
            <button
              onClick={() => setBotStatusFilter((prev) => (prev === 'stopped' ? 'all' : 'stopped'))}
              className={cn(
                'px-2 py-1 rounded transition-colors',
                botStatusFilter === 'stopped'
                  ? 'bg-quant-gold/10 text-quant-gold border border-quant-gold/30 font-semibold'
                  : 'text-muted-foreground hover:text-foreground'
              )}
            >
              停止 {unified.length - running}
            </button>
            <span className="text-muted-foreground">·</span>
            <button
              onClick={() =>
                setBotSort((prev) =>
                  prev == null || prev.key !== 'equity'
                    ? { key: 'equity', dir: 'desc' }
                    : prev.dir === 'desc'
                      ? { key: 'equity', dir: 'asc' }
                      : null
                )
              }
              className={cn(
                'px-2 py-1 rounded transition-colors',
                botSort?.key === 'equity' ? 'text-quant-gold font-semibold underline underline-offset-4' : 'text-quant-gold hover:opacity-80'
              )}
            >
              投入 ${formatCurrency(totalEquity)}
              {botSort?.key === 'equity' ? (botSort.dir === 'desc' ? ' ▼' : ' ▲') : ''}
            </button>
            <button
              onClick={() =>
                setBotSort((prev) =>
                  prev == null || prev.key !== 'pnl'
                    ? { key: 'pnl', dir: 'desc' }
                    : prev.dir === 'desc'
                      ? { key: 'pnl', dir: 'asc' }
                      : null
                )
              }
              className={cn(
                'px-2 py-1 rounded transition-colors',
                botSort?.key === 'pnl' ? 'font-semibold underline underline-offset-4' : 'hover:opacity-80',
                totalPnl >= 0 ? 'text-quant-green' : 'text-quant-red'
              )}
            >
              盈亏 {totalPnl >= 0 ? '+' : ''}${formatCurrency(totalPnl)}
              {botSort?.key === 'pnl' ? (botSort.dir === 'desc' ? ' ▼' : ' ▲') : ''}
            </button>
          </div>
          <span className="flex-1" />
          <Button variant="primary" size="sm" leftIcon={<Plus className="w-3 h-3" />} onClick={() => setWizard('menu')}>
            新建机器人
          </Button>
        </div>

        {/* 统一管理中心：网格/马丁/华尔街/补仓/AI/现货策略/合约策略 */}
        <>
        {/* 类型筛选 chips */}
        <div className="flex flex-wrap items-center gap-2">
          {FILTER_OPTIONS.map((f) => (
            <button
              key={f.key}
              onClick={() => setTypeFilter(f.key)}
              className={cn(
                'px-3 py-1.5 rounded-full text-xs font-medium border transition-colors',
                typeFilter === f.key
                  ? 'bg-quant-gold/10 text-quant-gold border-quant-gold/30'
                  : 'border-quant-border text-muted-foreground hover:text-foreground hover:border-quant-gold/20'
              )}
            >
              {f.label}
              <span className="ml-1.5 text-[10px] opacity-70">{countOf(f.key)}</span>
            </button>
          ))}
          {/* AI 相关入口（AI 研究导航组已精简，入口迁入机器人中心） */}
          <span className="ml-auto flex items-center gap-2">
            <button
              onClick={() => navigate('/bots/dip')}
              className="px-3 py-1.5 rounded-full text-xs text-quant-gold border border-quant-gold/40 hover:bg-quant-gold/10 transition-colors"
            >
              现货抄底机器人 →
            </button>
            <button
              onClick={() => navigate('/bots/ai')}
              className="px-3 py-1.5 rounded-full text-xs text-muted-foreground border border-quant-border hover:text-foreground transition-colors"
            >
              AI 机器人市场 →
            </button>
            <button
              onClick={() => navigate('/ai/freqai')}
              className="px-3 py-1.5 rounded-full text-xs text-muted-foreground border border-quant-border hover:text-foreground transition-colors"
            >
              FreqAI →
            </button>
            <button
              onClick={() => navigate('/model-management')}
              className="px-3 py-1.5 rounded-full text-xs text-muted-foreground border border-quant-border hover:text-foreground transition-colors"
            >
              模型管理 →
            </button>
          </span>
        </div>

        {/* 卡片网格 */}
        <SectionCard
          title="机器人列表"
          headerAction={
            <div className="flex items-center gap-3 flex-wrap">
              <button
                onClick={toggleSelectAll}
                className={cn(
                  'flex items-center gap-1.5 text-xs transition-colors',
                  allFilteredSelected ? 'text-quant-gold font-semibold' : 'text-muted-foreground hover:text-foreground'
                )}
              >
                {allFilteredSelected ? '取消全选' : '全选'}
              </button>
              {selectedBots.length > 0 && (
                <>
                  <span className="text-xs text-muted-foreground">已选 {selectedBots.length}</span>
                  <button
                    onClick={() => batchAction('start')}
                    className="px-2.5 py-1 rounded bg-quant-bg border border-quant-border text-[11px] text-muted-foreground hover:text-foreground hover:border-quant-gold/30 transition-colors"
                  >
                    启动
                  </button>
                  <button
                    onClick={() => batchAction('stop')}
                    className="px-2.5 py-1 rounded bg-quant-bg border border-quant-border text-[11px] text-muted-foreground hover:text-foreground hover:border-quant-gold/30 transition-colors"
                  >
                    停止
                  </button>
                  <button
                    onClick={() => batchAction('delete')}
                    className="px-2.5 py-1 rounded bg-quant-bg border border-quant-red/30 text-[11px] text-quant-red hover:bg-quant-red/10 transition-colors"
                  >
                    删除
                  </button>
                </>
              )}
              <span className="text-xs text-[#8a8a8a]">{filtered.length} 个</span>
            </div>
          }
        >
          {isLoading ? (
            <div className="grid grid-cols-2 md:grid-cols-3 xl:grid-cols-4 gap-3">
              {Array.from({ length: 4 }).map((_, i) => (
                <Skeleton key={i} className="h-32 rounded-xl" />
              ))}
            </div>
          ) : filtered.length === 0 ? (
            <EmptyState
              icon={<Bot className="w-8 h-8" />}
              title={typeFilter === 'all' ? '暂无机器人' : `暂无${FILTER_OPTIONS.find((f) => f.key === typeFilter)?.label}类机器人`}
              description="点击右上角「新建机器人」选择类型创建"
              actionLabel="新建机器人"
              onAction={() => setWizard('menu')}
            />
          ) : (
            <div className="grid grid-cols-2 md:grid-cols-3 xl:grid-cols-4 gap-3">
              {filtered.map((bot) => (
                <UnifiedBotCard
                  key={`${bot.kind}-${bot.id}`}
                  bot={bot}
                  actionLoadingId={actionLoadingId}
                  selected={selectedIds.has(bot.id)}
                  onToggleSelect={toggleSelect}
                  onStart={handleStart}
                  onStop={handleStop}
                  onDelete={handleDelete}
                  onEdit={(b) => {
                    if (b.running) {
                      toast('info', '请先停止机器人再编辑')
                      return
                    }
                    setEditingBot(b)
                  }}
                  onDetail={(b) => (b.kind === 'grid' ? setGridDetailBot(b) : setDetailBot(b))}
                />
              ))}
            </div>
          )}
        </SectionCard>
        </>
      </div>

      {/* 新建入口：现货/合约策略 → /create；AI → 机器人页/参数向导 */}
      {/* 第 1 级：现货/合约/AI */}
      {wizard === 'menu' && (
        <ModalShell title="新建机器人" subtitle="第 1 步：选择市场" onClose={() => setWizard(null)}>
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            {LEVEL1_TEMPLATES.map((t) => (
              <button
                key={t.key}
                onClick={() => {
                  if (t.key === 'ai') {
                    setWizard(null)
                    navigate('/bots/ai')
                  } else if (t.key === 'custom') {
                    setWizard('custom')
                  } else {
                    setWizard(t.key)
                  }
                }}
                className="flex items-start gap-3 p-4 rounded-xl border border-quant-border text-left transition-all hover:border-quant-gold/30 hover:bg-quant-gold/5"
              >
                <div className="w-10 h-10 rounded-lg bg-quant-gold/10 text-quant-gold flex items-center justify-center shrink-0">
                  {t.icon}
                </div>
                <div className="min-w-0">
                  <div className="text-xs font-semibold text-foreground">{t.title}</div>
                  <div className="text-[10px] text-muted-foreground leading-relaxed mt-0.5">{t.desc}</div>
                </div>
              </button>
            ))}
          </div>
        </ModalShell>
      )}

      {/* 第 2 级：现货/合约的具体策略类型（STRAT_TYPES 驱动，与后端 param-defs 对齐） */}
      {(wizard === 'spot' || wizard === 'contract') && (
        <ModalShell
          title={wizard === 'spot' ? '现货策略' : '合约策略'}
          subtitle="第 2 步：选择策略类型"
          onClose={() => setWizard('menu')}
        >
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            {(STRAT_TYPES[wizard] || []).map((t) => (
              <button
                key={t.value}
                onClick={() => {
                  setWizard(null)
                  navigate(`/create?market=${wizard}&type=${t.value}`)
                }}
                className="flex items-center gap-3 p-4 rounded-xl border border-quant-border text-left transition-all hover:border-quant-gold/30 hover:bg-quant-gold/5"
              >
                <div className="w-2 h-2 rounded-full bg-quant-gold shrink-0" />
                <div className="min-w-0">
                  <div className="text-xs font-semibold text-foreground">{t.label}</div>
                  <div className="text-[10px] text-muted-foreground mt-0.5">{t.value}</div>
                </div>
              </button>
            ))}
          </div>
          {/* 指标策略（币富模型：智能补仓/移动止盈壳 + 预选开仓指标；含补仓/移动止盈全套） */}
          <div className="mt-4 pt-3 border-t border-quant-border">
            <div className="text-[10px] text-muted-foreground mb-2">指标策略（含补仓/移动止盈）</div>
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
              {INDICATOR_STRAT_SHORTCUTS.map((t) => (
                <button
                  key={t.value}
                  onClick={() => {
                    setWizard(null)
                    const craType = wizard === 'contract' ? 'cra_contract' : 'cra_spot'
                    navigate(`/create?market=${wizard}&type=${craType}&indicator=${t.indicator}`)
                  }}
                  className="flex items-center gap-3 p-4 rounded-xl border border-quant-border text-left transition-all hover:border-quant-gold/30 hover:bg-quant-gold/5"
                >
                  <div className="w-2 h-2 rounded-full bg-quant-gold shrink-0" />
                  <div className="min-w-0">
                    <div className="text-xs font-semibold text-foreground">{t.label}</div>
                    <div className="text-[10px] text-muted-foreground mt-0.5">{t.indicator}</div>
                  </div>
                </button>
              ))}
            </div>
          </div>
        </ModalShell>
      )}
      {/* AI 自定义机器人参数向导 */}
      {wizard === 'custom' && (
        <BotCreateModal
          open
          botType="custom"
          aiPreset={null}
          editBot={null}
          onCancel={() => setWizard(null)}
          onCreated={() => {
            setWizard(null)
            void queryClient.invalidateQueries({ queryKey: ['strategies'] })
          }}
          onUpdated={() => setWizard(null)}
        />
      )}

      {/* 策略实例详情：RuntimePanel + 资金三件套（策略管理页价值保留） */}
      {detailBot?.strategy && (        <ModalShell title={detailBot.name} subtitle="实时运行状态" onClose={() => setDetailBot(null)}>
          <div className="space-y-4">
            <StrategyRuntimeSummary
              snapshot={detailSnapshot.snapshot}
              strategy={detailBot.strategy}
              runtime={detailSnapshot.runtime}
              isLoading={detailSnapshot.isLoading}
            />
            <RuntimePanel
              strategy={detailBot.strategy}
              runtimeData={detailSnapshot.runtime}
              /* 止盈三卡已在持仓面板「止盈」分区展示（同一份数据），此处不再重复 */
              showTakeProfitStats={false}
            />
            <StrategyTradeHistory strategy={detailBot.strategy} />
            <div className="flex items-center justify-end gap-2 pt-2 border-t border-quant-border">
              <button
                className="px-4 py-2 rounded-lg border border-quant-border text-xs text-muted-foreground hover:text-foreground transition-colors"
                onClick={() => setDetailBot(null)}
              >
                关闭
              </button>
              <button
                className="px-4 py-2 rounded-lg bg-quant-gold text-white text-xs font-medium hover:opacity-90 transition-opacity"
                onClick={() => {
                  const m = detailBot.strategy?.market_type === 'spot' ? 'spot' : 'contract'
                  navigate(`/create?market=${m}&id=${detailBot.id}`)
                }}
              >
                编辑
              </button>
            </div>
          </div>
        </ModalShell>
      )}

      {/* 网格详情：模式/净头寸/双腿格子状态与盈亏（A1.3） */}
      {gridDetailBot && <GridDetailModal bot={gridDetailBot} onClose={() => setGridDetailBot(null)} />}

      {/* 编辑马丁/华尔街 */}
      {editingBot && (
        <ModalShell
          title={`编辑: ${editingBot.name}`}
          subtitle="修改策略参数"
          wide
          onClose={() => setEditingBot(null)}
        >
          <EditStrategyBotModal bot={editingBot} onDone={() => setEditingBot(null)} />
        </ModalShell>
      )}
    </div>
  )
}

/* ── 策略实例详情头部：单一持仓快照 → 主卡 + 仓位 / 盈亏拆解 / 风控口径 ──
 * 口径见 lib/positionMetrics.ts（与 gateway StrategyPaperPnL 同账本）。
 * 本次修复：
 * - 旧 fmtPnl(0) 把「已实现盈亏 = 0」渲染成 '-'，掩盖了权益里少掉的账目；
 * - 旧汇总卡读列表接口、运行面板读 runtime 接口，两路数据时点不同步；
 * - 收益率未标注分母，扣费后浮亏被误当成纯价格盈亏；
 * - 强平价 / 维持保证金率 / 费用后端未上报，一律显示「—」，不填估算值。 */
function StrategyRuntimeSummary({
  snapshot,
  strategy,
  runtime,
  isLoading,
}: {
  snapshot: PositionSnapshot | null
  /** 止盈口径来自策略真实配置（静态比例 / 移动止盈档位）。 */
  strategy?: StrategyItem | null
  /** runtime 在此只取「本轮持仓首笔成交时刻」（position_open_time）。 */
  runtime?: StrategyRuntimeResponse | null
  isLoading?: boolean
}) {
  if (!snapshot) {
    return (
      <div className="rounded-xl border border-quant-border bg-quant-card p-4 text-xs text-muted-foreground">
        暂无持仓快照
      </div>
    )
  }
  return (
    <StrategyRuntimeSummaryBody
      snapshot={snapshot}
      strategy={strategy}
      runtime={runtime}
      isLoading={isLoading}
    />
  )
}

/** 「在仓时长」每秒刷新：锚点是引擎透出的首笔成交时刻，没有就显示「—」（不编时长）。 */
function useHoldingDuration(openedAtMs: number | null, active: boolean): string {
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    if (!active || openedAtMs == null) return
    const id = window.setInterval(() => setNow(Date.now()), 1000)
    return () => window.clearInterval(id)
  }, [active, openedAtMs])
  if (openedAtMs == null) return '—'
  return fmtDuration(Math.max(0, now - openedAtMs))
}

function StrategyRuntimeSummaryBody({
  snapshot,
  strategy,
  runtime,
  isLoading,
}: {
  snapshot: PositionSnapshot
  strategy?: StrategyItem | null
  runtime?: StrategyRuntimeResponse | null
  isLoading?: boolean
}) {
  const s = snapshot
  const m = derivePositionMetrics(s)
  const notes = describeConsistency(m.consistency)
  const sourceLabel = isLoading ? '行情加载中' : describePriceSource(s.priceSource)
  /**
   * 保证金占用率：实盘优先用交易所真实值（初始保证金 ÷ 账户权益，全仓账户口径）；
   * 未接入/模拟盘回退「权益 ÷ 保证金」的比例（这是策略自身口径，不是账户占用率）。
   */
  const equityToMargin =
    s.equity != null && s.margin != null && s.margin > 0 ? (s.equity / s.margin) * 100 : null
  const marginUsage = s.marginUsagePct ?? equityToMargin
  const marginUsageIsExchange = s.marginUsagePct != null
  const barPct = marginUsage == null ? 0 : Math.max(0, Math.min(100, marginUsage))
  const barColor =
    (m.netPnl ?? 0) > 0 ? 'bg-quant-green' : (m.netPnl ?? 0) < 0 ? 'bg-quant-red' : 'bg-quant-gold'
  /* 距强平：当前价到强平价的百分比距离，由真实强平价与标记价推导，不填估算值 */
  const liqDistance =
    s.distToLiqPct ??
    (s.liquidationPrice != null && s.markPrice != null && s.markPrice > 0
      ? (Math.abs(s.liquidationPrice - s.markPrice) / s.markPrice) * 100
      : null)
  const baseAsset = s.symbol?.split('/')[0] ?? null

  /* 止盈：目标价由快照真实均价 × 配置档位算出，回撤取移动止盈首档； */
  const tp = deriveTakeProfitPlan({
    side: s.side,
    avgPrice: s.avgPrice,
    markPrice: s.markPrice,
    inPosition: s.inPosition,
    tpMode: strategy?.tp_mode,
    takeProfitRatio: strategy?.take_profit_ratio,
    profitCallback: strategy?.profit_callback,
    tiers: strategy?.moving_take_profit_tiers,
  })
  const openedAt = runtime?.status?.position_open_time ?? null
  const holding = useHoldingDuration(openedAt, s.inPosition === true)

  return (
    <div>
      {/* 状态条：与主卡分离；方向/杠杆并成一个浅蓝徽标，快照时间始终贴右 */}
      <div className="mb-3 flex flex-wrap items-center gap-2">
        <span className="text-[15px] font-medium leading-5 text-foreground">{s.symbol ?? '—'}</span>
        {(s.inPosition || s.leverage != null) && (
          <span className="inline-flex h-5 items-center rounded-md bg-quant-gold/10 px-2 text-[11px] leading-none text-quant-gold">
            {s.inPosition ? (s.side === 'short' ? '做空' : s.side === 'long' ? '做多' : '持仓') : ''}
            {s.inPosition && s.leverage != null ? ' · ' : ''}
            {s.leverage != null ? `${s.leverage}x` : ''}
          </span>
        )}
        <span className="ml-auto whitespace-nowrap text-right text-[11px] leading-4 text-muted-foreground">
          {sourceLabel} · {new Date(s.capturedAt).toLocaleTimeString('zh-CN', { hour12: false })}
        </span>
      </div>

      {/* 主卡：内边距与分区卡同为 12px；标签占两行、三个数值同一基线 */}
      <div className="rounded-xl border border-quant-border bg-quant-card px-3 py-4">
        <div className="grid grid-cols-3 gap-3">
          <div className="min-w-0">
            <div className="line-clamp-2 h-8 text-[12px] leading-4 text-muted-foreground">当前权益</div>
            <div className="mt-1 truncate font-mono text-[22px] font-bold leading-7 tabular-nums text-foreground">
              {fmtMoney(s.equity)}
            </div>
          </div>
          <div className="min-w-0">
            <div className="line-clamp-2 h-8 text-[12px] leading-4 text-muted-foreground">净盈亏（含费）</div>
            <div className={cn('mt-1 truncate font-mono text-[22px] font-bold leading-7 tabular-nums', pnlTone(m.netPnl))}>
              {fmtPnl(m.netPnl)}
            </div>
          </div>
          <div className="min-w-0">
            <div className="line-clamp-2 h-8 text-[12px] leading-4 text-muted-foreground">收益率 ÷ 保证金</div>
            <div className={cn('mt-1 truncate font-mono text-[22px] font-bold leading-7 tabular-nums', pnlTone(m.roiOnMargin))}>
              {fmtPct(m.roiOnMargin, true)}
            </div>
          </div>
        </div>

        <div className="mt-4">
          <div className="mb-2 flex items-baseline justify-between gap-3 text-[12px] leading-4 text-muted-foreground">
            <span className="truncate">
              {marginUsageIsExchange ? '保证金占用率（交易所）' : '保证金占用率'}{' '}
              <span className="font-mono tabular-nums text-foreground">{fmtPct(marginUsage)}</span>
            </span>
            {liqDistance != null && (
              <span className="shrink-0 text-right font-mono tabular-nums">
                距强平 {fmtPct(liqDistance)}
              </span>
            )}
          </div>
          <div className="h-1.5 overflow-hidden rounded-full bg-quant-bg-tertiary">
            <div className={cn('h-full rounded-full transition-all', barColor)} style={{ width: `${barPct}%` }} />
          </div>
        </div>
      </div>

      <SummarySection title="仓位" hint="名义仓位按均价口径">
        <SummaryStat label="持仓数量" value={fmtQty(s.qty)} note={baseAsset ?? undefined} />
        <SummaryStat label="持仓均价" value={fmtPrice(s.avgPrice)} />
        <SummaryStat label="标记价 / 现价" value={fmtPrice(s.markPrice)} tone="text-quant-gold" hint={sourceLabel} />
        <SummaryStat label="名义仓位" value={fmtMoney(s.notional)} hint="数量 × 均价" />
        <SummaryStat label="杠杆倍数" value={s.leverage != null ? `${s.leverage}x` : '—'} />
        <SummaryStat
          label="持仓方向"
          value={s.side === 'short' ? '做空' : s.side === 'long' ? '做多' : '—'}
          mono={false}
        />
      </SummarySection>

      <SummarySection title="盈亏拆解" hint="费用与浮亏分离">
        <SummaryStat
          label="浮动盈亏（纯价格）"
          value={fmtPnl(m.purePricePnl)}
          tone={pnlTone(m.purePricePnl)}
          hint="方向 × (现价 − 均价) × 数量"
        />
        <SummaryStat label="手续费累计" value={fmtMoney(s.totalFees)} hint="成交账本逐笔双边计提" />
        <SummaryStat
          label="隐含费用（推算）"
          value={fmtPnl(m.consistency.impliedFees)}
          tone={pnlTone(m.consistency.impliedFees)}
          hint="浮动净额 − 纯价格盈亏"
        />
        <SummaryStat
          label="已实现盈亏（扣费后）"
          value={fmtPnl(s.realizedPnl)}
          tone={pnlTone(s.realizedPnl)}
          note={s.realizedPnl == null ? '未上报' : undefined}
          hint="历史平仓扣费后净额"
        />
        <SummaryStat
          label="收益率 ÷ 保证金"
          value={fmtPct(m.roiOnMargin, true)}
          tone={pnlTone(m.roiOnMargin)}
        />
        <SummaryStat
          label="收益率 ÷ 名义仓位"
          value={fmtPct(m.roiOnNotional, true)}
          tone={pnlTone(m.roiOnNotional)}
        />
      </SummarySection>

      <SummarySection
        title="风控与订单"
        hint={s.riskSnapshotAt ? `交易所快照 ${new Date(s.riskSnapshotAt).toLocaleTimeString('zh-CN', { hour12: false })}` : '未上报字段不填估算值'}
      >
        <SummaryStat label="占用保证金" value={fmtMoney(s.margin)} hint="本策略账本占用保证金" />
        <SummaryStat
          label="账户权益（全仓）"
          value={fmtMoney(s.accountEquity)}
          note={s.accountEquity == null ? '未上报' : '交易所'}
          hint="交易所 totalMarginBalance，多策略共用"
        />
        <SummaryStat
          label="真实占用率"
          value={fmtPct(s.marginUsagePct)}
          note={s.marginUsagePct == null ? '未上报' : '交易所'}
          hint="初始保证金 ÷ 账户权益"
        />
        <SummaryStat
          label="维持保证金"
          value={fmtMoney(s.accountMaintMargin)}
          note={s.accountMaintMargin == null ? '未上报' : '交易所'}
          hint="交易所 totalMaintMargin"
        />
        <SummaryStat
          label="强平价"
          value={fmtPrice(s.liquidationPrice)}
          note={s.liquidationPriceSource === 'exchange' ? '交易所' : s.liquidationPrice != null ? '推算' : undefined}
          hint={s.liquidationPriceSource === 'exchange' ? 'positionRisk 实时值（全仓）' : '配置 mmr + 账本均价/杠杆推算'}
        />
        <SummaryStat
          label="维持保证金率"
          value={fmtPct(s.maintenanceMarginRate != null ? s.maintenanceMarginRate * 100 : null)}
          note={s.maintenanceMarginRate != null ? (s.liquidationPriceSource === 'exchange' ? '交易所' : '配置默认') : undefined}
          hint={s.liquidationPriceSource === 'exchange' ? 'maintMargin ÷ 名义仓位' : '非账户实时值'}
        />
        <SummaryStat label="距强平" value={fmtPct(liqDistance)} hint="|强平价 − 标记价| ÷ 标记价" />
        <SummaryStat label="保证金率" value={fmtPct(m.marginRate)} hint="保证金 ÷ 名义仓位" />

      </SummarySection>

      {/* 止盈：承接图稿的「止盈位置 / 移动止盈回撤 / 在仓时长」，紧贴下方运行面板的
          移动止盈档位；值全部来自策略真实配置 + 快照均价 + 引擎首笔成交时刻 */}
      <SummarySection
        title="止盈"
        hint={
          tp.mode === 'moving'
            ? '移动止盈按档位触发'
            : tp.mode === 'static'
              ? '静态止盈单一目标价'
              : '未配置止盈参数'
        }
      >
        <SummaryStat
          label="止盈位置"
          value={fmtPrice(tp.target)}
          tone="text-quant-gold"
          note={tp.basis ?? (s.inPosition === false ? '未持仓' : undefined)}
          hint={
            tp.distancePct != null
              ? `${tp.basisFull ?? ''} · 距标记价 ${fmtPct(tp.distancePct)}`.trim()
              : tp.basisFull ?? '均价 × 止盈档位'
          }
        />
        <SummaryStat
          label="移动止盈回撤"
          value={tp.drawback != null ? `${(tp.drawback * 100).toFixed(0)}%` : '—'}
          note={tp.mode === 'moving' ? '触发后回撤平仓' : '静态止盈无回撤档'}
          hint="移动止盈首档 drawback：达到目标价后按该比例回撤平仓"
        />
        <SummaryStat
          label="在仓时长"
          value={holding}
          mono={false}
          note={
            openedAt != null
              ? undefined
              : s.inPosition === true
                ? '引擎未透出'
                : undefined
          }
          hint="自首笔成交时刻起算，每秒刷新；引擎未透出开仓时刻时显示「—」"
        />
      </SummarySection>

      {/* 口径说明收成一行：点开才展开收益口径 / 数据来源 / 勾稽差异，不占卡片版式 */}
      <div className="mt-4 text-[11px] leading-relaxed text-muted-foreground">
        <details>
          <summary className="cursor-pointer select-none hover:text-foreground">
            数据口径 · {notes.length > 0 ? `${notes.length} 处勾稽差异` : '一致'}
          </summary>
          <div className="mt-1 space-y-1">
            <div className="truncate">
              口径：收益率 =（当前权益 − 占用保证金）÷ 占用保证金 · 数据来源：
              {s.riskDataSource ?? 'gateway 未透出口径说明'}
            </div>
            <div>名义仓位 = 数量 × 均价；浮动盈亏为扣费后净额（开仓手续费摊入）。</div>
            <div>权益 = 保证金 + 已实现 + 浮动；收益率 =（权益 − 保证金）÷ 保证金。</div>
            {notes.map((note) => (
              <div key={note} className="text-quant-gold">· {note}</div>
            ))}
          </div>
        </details>
      </div>
    </div>
  )
}

function SummarySection({
  title,
  hint,
  children,
}: {
  title: string
  hint?: string
  children: React.ReactNode
}) {
  return (
    <>
      <div className="mb-2 mt-6 flex items-baseline gap-2">
        <span className="text-[13px] font-semibold leading-5 text-foreground/80">{title}</span>
        {hint && <span className="truncate text-[11px] leading-4 text-muted-foreground">{hint}</span>}
      </div>
      <div className="grid grid-cols-2 gap-2 sm:grid-cols-3">{children}</div>
    </>
  )
}

function SummaryStat({
  label,
  value,
  tone,
  note,
  hint,
  mono = true,
}: {
  label: string
  value: string
  tone?: string
  /** 数值后的小字备注（如单位、未上报、未结算），与图稿一致只占一行 */
  note?: string
  /** 完整口径说明，放 title 里 hover 可见，不占卡片版式 */
  hint?: string
  /** 数值是否等宽字体：价格/金额用等宽对齐，方向等文字类关掉 */
  mono?: boolean
}) {
  return (
    /* 标签固定两行、数值压底：同一行卡片等高，数值落在同一条基线 */
    <div
      title={hint}
      className="flex min-h-[84px] min-w-0 flex-col rounded-lg border border-transparent bg-quant-bg-secondary p-3 dark:border-quant-border"
    >
      <div className="line-clamp-2 h-8 text-[12px] leading-4 text-muted-foreground">{label}</div>
      <div className="mt-auto flex items-baseline gap-1.5">
        <span
          className={cn(
            'truncate text-[16px] font-bold leading-5',
            mono && 'font-mono tabular-nums',
            tone || 'text-foreground',
          )}
        >
          {value}
        </span>
        {note && <span className="shrink-0 text-[10px] leading-4 text-muted-foreground">{note}</span>}
      </div>
    </div>
  )
}

/* ── 通用弹层壳（对齐项目弹窗惯例） ── */
function ModalShell({
  title,
  subtitle,
  wide,
  onClose,
  children,
}: {
  title: string
  subtitle?: string
  wide?: boolean
  onClose: () => void
  children: React.ReactNode
}) {
  return (
    <div
      role="dialog"
      aria-modal="true"
      className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 backdrop-blur-sm p-4"
      onClick={onClose}
      onKeyDown={(e) => {
        if (e.key === 'Escape') onClose()
      }}
      tabIndex={-1}
    >
      <div
        role="document"
        className={cn(
          'w-full flex flex-col rounded-2xl border border-quant-border bg-quant-card shadow-2xl overflow-hidden',
          wide ? 'max-w-3xl max-h-[90vh]' : 'max-w-xl max-h-[85vh]'
        )}
        onClick={(e) => e.stopPropagation()}
      >
        <div className="flex items-center justify-between px-6 py-4 border-b border-quant-border shrink-0">
          <div className="flex items-center gap-2">
            <Settings2 className="w-4 h-4 text-quant-gold" />
            <div>
              <h3 className="text-sm font-bold">{title}</h3>
              {subtitle && <p className="text-[10px] text-muted-foreground mt-0.5">{subtitle}</p>}
            </div>
          </div>
          <button
            onClick={onClose}
            aria-label="关闭"
            className="w-8 h-8 rounded-lg border border-quant-border flex items-center justify-center text-muted-foreground hover:text-foreground hover:border-quant-gold/30 transition-colors"
          >
            ✕
          </button>
        </div>
        <div className="flex-1 overflow-y-auto p-6">{children}</div>
      </div>
    </div>
  )
}

export default BotsCenter
