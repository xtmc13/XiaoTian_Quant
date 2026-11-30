import { useEffect, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Activity, Layers, TrendingUp, TrendingDown, Crosshair, Timer, Loader2 } from 'lucide-react'
import { strategyApi } from '@/lib/api'
import type { StrategyItem, StrategyRuntimeResponse, StrategyRuntimeStatus } from '@/types'
import { cn } from '@/lib/utils'
import { EmptyState } from '@/components/ui/EmptyState'
import { ManualActionPanel } from '@/components/strategy/ManualActionPanel'
import { useI18n } from '@/i18n'
import { RUNTIME_POLL_MS } from '@/hooks/usePositionSnapshot'
import { fmtPrice, deriveTakeProfitPlan } from '@/lib/positionMetrics'

/** 在仓时长每秒刷新，不再停留在打开弹层那一刻的静态文本。 */
function useHoldingDuration(startedAt?: string, active = true): string {
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    if (!active || !startedAt) return
    const id = window.setInterval(() => setNow(Date.now()), 1000)
    return () => window.clearInterval(id)
  }, [active, startedAt])
  return formatDuration(startedAt, now)
}

function formatDuration(startedAt?: string, now = Date.now()): string {
  if (!startedAt) return '—'
  const ts = Date.parse(startedAt)
  if (!isFinite(ts)) return '—'
  const ms = now - ts
  if (ms < 0) return '—'
  const totalSec = Math.floor(ms / 1000)
  const mins = Math.floor(totalSec / 60)
  if (mins < 1) return `${totalSec} 秒`
  if (mins < 60) return `${mins} 分 ${totalSec % 60} 秒`
  const hours = Math.floor(mins / 60)
  if (hours < 24) return `${hours} 小时 ${mins % 60} 分`
  const days = Math.floor(hours / 24)
  return `${days} 天 ${hours % 24} 小时`
}

function PanelStat({
  label,
  value,
  valueColor,
  hint,
}: {
  label: string
  value: string
  valueColor?: string
  hint?: string
}) {
  return (
    <div className="p-3 rounded-lg bg-quant-bg border border-quant-border min-w-0">
      <div className="text-[10px] text-muted-foreground truncate">{label}</div>
      <div className={cn('text-sm font-bold font-mono truncate', valueColor || 'text-foreground')}>{value}</div>
      {hint && <div className="text-[9px] text-muted-foreground mt-0.5">{hint}</div>}
    </div>
  )
}

/**
 * 运行中策略实时面板（P0-1）：5s 轮询 runtime 接口，展示止盈档位/在仓时长/
 * 加仓阶梯进度/下一档距离。现价、均价、数量、方向与盈亏由顶部快照汇总卡
 * 统一展示，本面板不再重复，避免同屏两处数据时点错位。未运行时由父组件渲染 EmptyState。
 */
export function RuntimePanel({
  strategy,
  runtimeData,
  showTakeProfitStats = true,
}: {
  strategy: StrategyItem
  /** 由 usePositionSnapshot 统一注入时，本组件不再自己轮询，避免两路数据时点错位。 */
  runtimeData?: StrategyRuntimeResponse | null
  /** 止盈三卡是否在本面板渲染：持仓面板已展示同一份止盈数据时传 false，避免重复。 */
  showTakeProfitStats?: boolean
}) {
  const { t } = useI18n()
  const external = runtimeData !== undefined
  const query = useQuery<StrategyRuntimeResponse>({
    queryKey: ['strategy-runtime', strategy.id],
    queryFn: () => strategyApi.runtime(strategy.id),
    refetchInterval: RUNTIME_POLL_MS,
    enabled: strategy.status === 'running' && !external,
  })
  // hook 必须无条件调用，放在所有 early return 之前。
  const holding = useHoldingDuration(strategy.updated_at, strategy.status === 'running')
  const data: StrategyRuntimeResponse | null | undefined = external ? runtimeData : query.data
  const isLoading = external ? runtimeData == null : query.isLoading
  const isError = external ? false : query.isError

  if (strategy.status !== 'running') {
    return (
      <EmptyState
        icon={<Activity className="w-6 h-6" />}
        title="启动后展示实时运行状态"
        description="策略启动后，这里将显示止盈档位、在仓时长与加仓阶梯进度"
      />
    )
  }
  if (isLoading && !data) {
    return <div className="text-xs text-muted-foreground py-6 text-center">加载运行状态...</div>
  }
  if (isError || !data) {
    return (
      <EmptyState
        icon={<Activity className="w-6 h-6" />}
        title="运行状态暂不可用"
        description="引擎未返回该策略的运行状态（可能尚未注册或类型不支持）"
      />
    )
  }

  const st: StrategyRuntimeStatus | null = data.status
  if (!st) {
    return (
      <EmptyState
        icon={<Activity className="w-6 h-6" />}
        title="暂无运行详情"
        description="引擎中未找到该策略的运行状态（仅 MACD/智能补仓系列策略提供）"
      />
    )
  }

  const price = data.price > 0 ? data.price : null
  const avg = st.avg_entry_price || st.entry_price
  const inPos = !!st.in_position
  const isShort = st.direction === 'short' || st.direction === 'SHORT'
  // 现价/均价/数量/方向与浮亏统一由顶部快照汇总卡展示，本面板只保留运行态字段，
  // 不再重复取数或渲染，避免两处口径分叉。

  // 止盈目标价：与持仓面板共用 deriveTakeProfitPlan（同一份真实配置），不在两处
  // 各算一套。静态止盈 = 均价 ×(1±比例)；移动止盈取首档（最先触发）档位比例算
  // 触发价，回撤比例是平仓触发条件而非目标价，故拆成「止盈位置 / 移动止盈回撤」。
  const tp = deriveTakeProfitPlan({
    side: isShort ? 'short' : st.direction ? 'long' : null,
    avgPrice: avg ?? null,
    markPrice: price,
    inPosition: inPos,
    tpMode: strategy.tp_mode,
    takeProfitRatio: strategy.take_profit_ratio,
    profitCallback: strategy.profit_callback,
    tiers: strategy.moving_take_profit_tiers,
  })

  const totalTiers = st.total_add_tiers ?? 0
  const triggered = st.add_positions_triggered ?? 0
  const ladderPct = totalTiers > 0 ? Math.min(100, (triggered / totalTiers) * 100) : 0

  return (
    <div className="space-y-3">
      {/* H4 平仓在途徽标：后端 RuntimeStatus.pending_close_kind 仅在途时透出
          （尾单/首尾止盈、反向止盈/止损、燃烧斩仓、手动减仓/清仓信号已发出
          待成交终态），键消失徽标即消失。未知 kind 回退原始字符串。 */}
      {st.pending_close_kind && (
        <div
          className="flex items-center gap-1.5 px-2.5 py-1.5 rounded-lg bg-quant-gold/10 border border-quant-gold/30 text-quant-gold text-[11px]"
          data-testid="pending-close-badge"
        >
          <Loader2 className="w-3 h-3 animate-spin" />
          {t('runtime.pending_close').replace(
            '{kind}',
            t(`runtime.pending_close.kind.${st.pending_close_kind}`, st.pending_close_kind)
          )}
        </div>
      )}

      {/* 运行态字段：止盈与回撤拆卡，价格统一精度，时长实时计时 */}
      {showTakeProfitStats && (
        <div className="grid grid-cols-2 sm:grid-cols-3 gap-2">
          <PanelStat label="止盈位置" value={fmtPrice(tp.target)} hint={tp.basisFull || undefined} />
          <PanelStat
            label="移动止盈回撤"
            value={tp.drawback != null ? `${(tp.drawback * 100).toFixed(0)}%` : '—'}
            hint={tp.drawback != null ? '触发后按回撤平仓' : '静态止盈无回撤档'}
          />
          <PanelStat label="在仓时长" value={inPos ? holding : '—'} />
        </div>
      )}

      {/* 加仓阶梯进度 + 距离 */}
      <div className="rounded-lg bg-quant-bg border border-quant-border p-3 space-y-2">
        <div className="flex items-center justify-between text-[11px]">
          <span className="text-muted-foreground flex items-center gap-1.5">
            <Layers className="w-3 h-3 text-quant-gold" />
            加仓阶梯
          </span>
          <span className="text-foreground font-mono">
            {inPos ? `${triggered}/${totalTiers} 档` : '未持仓'}
          </span>
        </div>
        <div className="h-2 rounded-full bg-quant-bg-tertiary overflow-hidden">
          <div
            className={cn('h-full rounded-full transition-all', triggered > 0 ? 'bg-quant-gold' : 'bg-transparent')}
            style={{ width: `${ladderPct}%` }}
          />
        </div>
        <div className="grid grid-cols-1 gap-2 pt-1">
          <div className="flex items-center gap-1.5 text-[11px] text-muted-foreground">
            <Crosshair className="w-3 h-3 text-quant-gold" />
            下一档补仓距离
            <span className="ml-auto font-mono text-foreground">
              {data.next_add_distance_pct != null ? `${data.next_add_distance_pct.toFixed(2)}%` : '-'}
            </span>
          </div>
        </div>
        {st.tp_mode === 'moving' && (
          <div className="text-[10px] text-muted-foreground">移动止盈模式无固定目标价，按回撤档位触发</div>
        )}
      </div>

      {/* G1 手动操控区（币富 #23/#24/#25/#28）：后端 RuntimeStatus 透出
          add_position_enabled = CRA 引擎实例才挂载（经典指标策略无此能力）。 */}
      {st.add_position_enabled !== undefined && (
        <ManualActionPanel strategy={strategy} status={st} price={price ?? undefined} />
      )}

      {/* 底部信息行：最近信号 + 已收 K 线 */}
      <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-[10px] text-muted-foreground">
        <span className="inline-flex items-center gap-1">
          <Activity className="w-3 h-3" />
          已收集 K 线 <span className="text-foreground font-mono">{st.bars_collected ?? 0}</span> 根
        </span>
        {st.last_signal_time ? (
          <span className="inline-flex items-center gap-1">
            {st.last_signal_direction === 'CLOSE' ? (
              <TrendingDown className="w-3 h-3 text-quant-red" />
            ) : (
              <TrendingUp className="w-3 h-3 text-quant-green" />
            )}
            最近信号{' '}
            <span className="text-foreground">{st.last_signal_direction || '-'}</span> ·{' '}
            {new Date(st.last_signal_time).toLocaleTimeString('zh-CN', { hour12: false })}
          </span>
        ) : (
          <span className="inline-flex items-center gap-1">
            <Timer className="w-3 h-3" /> 暂无信号
          </span>
        )}
        {st.loops_executed != null && st.loops_executed > 0 && (
          <span>
            已完成循环 <span className="text-foreground font-mono">{st.loops_executed}</span> 次
          </span>
        )}
      </div>
    </div>
  )
}

export default RuntimePanel
