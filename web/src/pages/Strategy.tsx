import { useState, useEffect, useMemo } from 'react'
import { useNavigate } from 'react-router-dom'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { strategyApi } from '@/lib/api'
import { cn, formatCurrency, formatPercent } from '@/lib/utils'
import { EmptyState } from '@/components/ui/EmptyState'
import { SectionCard } from '@/components/ui/SectionCard'
import { Skeleton } from '@/components/ui/Skeleton'
import { toast } from '@/lib/useToast'
import type { StrategyItem } from '@/types'
import {
  Pause,
  Pencil,
  Plus,
  Activity,
  TrendingUp,
  Sparkles,
  X,
  Layers,
  Play,
  Search,
  Trash2,
  Code2,
} from 'lucide-react'
import { StatusBadge, getStatusDot } from '@/components/strategy/StrategyList'

/* ─── Helpers ─── */
function useLocalStorage<T>(key: string, initial: T): [T, (v: T) => void] {
  const [val, setVal] = useState<T>(() => {
    try {
      return JSON.parse(localStorage.getItem(key) || 'null') ?? initial
    } catch {
      return initial
    }
  })
  useEffect(() => {
    localStorage.setItem(key, JSON.stringify(val))
  }, [key, val])
  return [val, setVal]
}

/* ─── Main Component ─── */
export function Strategy() {
  const [guideDismissed, setGuideDismissed] = useLocalStorage('strategy-guide-dismissed', false)

  return (
    <div className="h-full flex flex-col min-w-0">
      {/* Top Guide Bar */}
      {!guideDismissed && <GuideBar onDismiss={() => setGuideDismissed(true)} />}
      {/* Content */}
      <div className="flex-1 overflow-hidden">
        <StrategyManager />
      </div>
    </div>
  )
}

/* ═══════════════════════════════════════════════════════════════
   Guide Bar
   ═══════════════════════════════════════════════════════════════ */
function GuideBar({ onDismiss }: { onDismiss: () => void }) {
  const navigate = useNavigate()
  const steps = [
    { idx: 1, title: '编写或生成策略', desc: '在指标 IDE 用 AI 生成指标与策略代码' },
    { idx: 2, title: '回测验证', desc: '在历史数据上验证策略表现与风险' },
    { idx: 3, title: '部署运行', desc: '一键部署为实盘 / 模拟盘自动运行' },
  ]
  return (
    <div className="shrink-0 flex items-center gap-4 px-5 py-3 border-b border-quant-border bg-quant-bg-secondary">
      <div className="flex items-center gap-2 shrink-0">
        <Sparkles className="w-4 h-4 text-quant-gold" />
        <span className="text-sm font-semibold">快速入门</span>
      </div>
      <div className="flex-1 grid grid-cols-1 md:grid-cols-3 gap-2">
        {steps.map((s) => (
          <div
            key={s.idx}
            className="flex-1 flex items-start gap-2.5 rounded-xl bg-quant-bg/60 border border-quant-border/40 p-3"
          >
            <div className="w-6 h-6 rounded-full bg-gradient-to-br from-quant-gold to-purple-500 flex items-center justify-center text-[10px] font-bold text-foreground shrink-0">
              {s.idx}
            </div>
            <div className="min-w-0">
              <div className="text-xs font-semibold text-foreground">{s.title}</div>
              <div className="text-[10px] text-muted-foreground leading-relaxed mt-0.5">{s.desc}</div>
            </div>
          </div>
        ))}
      </div>
      <div className="flex items-center gap-2 shrink-0">
        <button
          onClick={() => navigate('/create')}
          className="px-3 py-2 rounded-lg bg-quant-gold/10 text-quant-gold border border-quant-gold/20 text-xs font-medium hover:bg-quant-gold/20 transition-colors flex items-center gap-1.5"
        >
          <Plus className="w-3.5 h-3.5" /> 启动策略机器人
        </button>
        <button
          onClick={() => navigate('/strategy/python')}
          className="px-3 py-2 rounded-lg bg-quant-card text-foreground border border-quant-border text-xs font-medium hover:border-quant-gold/40 transition-colors flex items-center gap-1.5"
        >
          <Code2 className="w-3.5 h-3.5" /> Python 策略
        </button>
        <button
          onClick={onDismiss}
          aria-label="关闭提示"
          className="w-8 h-8 rounded-lg border border-quant-border flex items-center justify-center text-muted-foreground hover:text-foreground hover:border-quant-gold/30 transition-colors"
        >
          <X className="w-3.5 h-3.5" />
        </button>
      </div>
    </div>
  )
}

/* ═══════════════════════════════════════════════════════════════
   Strategy Manager
   ═══════════════════════════════════════════════════════════════ */
type StatusFilter = 'all' | 'running' | 'stopped'

const STATUS_FILTERS: { key: StatusFilter; label: string }[] = [
  { key: 'all', label: '全部' },
  { key: 'running', label: '运行中' },
  { key: 'stopped', label: '已停止' },
]

function StrategyManager() {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const [search, setSearch] = useState('')
  const [statusFilter, setStatusFilter] = useState<StatusFilter>('all')
  const [actionLoadingId, setActionLoadingId] = useState<string | null>(null)
  const [detailKey, setDetailKey] = useState<string | null>(null)

  const { data: strategies, isLoading } = useQuery({ queryKey: ['strategies'], queryFn: () => strategyApi.list() })
  const list = (strategies || []) as StrategyItem[]
  const running = list.filter((s) => s.status === 'running').length
  const stopped = list.filter((s) => s.status === 'stopped').length
  const totalPnl = list.reduce((sum, s) => sum + (s.total_pnl || 0), 0)

  const refresh = () => queryClient.invalidateQueries({ queryKey: ['strategies'] })

  const handleToggle = async (s: StrategyItem) => {
    setActionLoadingId(s.id)
    try {
      if (s.status === 'running') {
        await strategyApi.stop(s.id)
        toast('success', `已停止: ${s.name}`)
      } else {
        await strategyApi.start(s.id)
        toast('success', `已启动: ${s.name}`)
      }
      refresh()
    } catch (e: unknown) {
      toast('error', '操作失败: ' + (e instanceof Error ? e.message : String(e)))
    } finally {
      setActionLoadingId(null)
    }
  }

  const handleDelete = async (s: StrategyItem) => {
    if (!confirm(`确定删除策略「${s.name}」？该操作不可恢复。`)) return
    setActionLoadingId(s.id)
    try {
      await strategyApi.delete(s.id)
      toast('success', `已删除: ${s.name}`)
      refresh()
    } catch (e: unknown) {
      toast('error', '删除失败: ' + (e instanceof Error ? e.message : String(e)))
    } finally {
      setActionLoadingId(null)
    }
  }

  const countOf = (f: StatusFilter) =>
    f === 'all' ? list.length : list.filter((s) => s.status === f).length

  const filtered = list.filter((s) => {
    if (statusFilter === 'running' && s.status !== 'running') return false
    if (statusFilter === 'stopped' && s.status !== 'stopped') return false
    if (search) {
      const q = search.toLowerCase()
      if (!s.name.toLowerCase().includes(q) && !(s.symbol || '').toLowerCase().includes(q)) return false
    }
    return true
  })

  // 按策略分类（指标优先，缺失回退策略类型）分组
  const groups = useMemo(() => {
    const map = new Map<string, { key: string; label: string; items: StrategyItem[] }>()
    for (const s of filtered) {
      const key = groupKey(s)
      const label = groupLabel(s)
      const g = map.get(key)
      if (g) g.items.push(s)
      else map.set(key, { key, label, items: [s] })
    }
    return [...map.values()]
      .map((g) => ({
        ...g,
        running: g.items.filter((i) => i.status === 'running').length,
      }))
      .sort((a, b) => b.running - a.running || a.label.localeCompare(b.label))
      .map((g) => ({
        ...g,
        items: [...g.items].sort(
          (a, b) => (a.status === 'running' ? -1 : 1) - (b.status === 'running' ? -1 : 1) || a.name.localeCompare(b.name)
        ),
      }))
  }, [filtered])

  const detailGroup = groups.find((g) => g.key === detailKey) ?? null

  return (
    <div className="h-full overflow-y-auto p-5">
      <div className="mx-auto max-w-[1200px] space-y-5">
        {/* 统计 */}
        <div className="grid grid-cols-2 md:grid-cols-4 gap-3">
          {isLoading ? (
            Array.from({ length: 4 }).map((_, i) => <Skeleton key={i} variant="card" height={72} />)
          ) : (
            <>
              <StatCard icon={Layers} label="总策略数" value={String(list.length)} />
              <StatCard icon={Activity} label="运行中" value={String(running)} color="text-quant-green" />
              <StatCard icon={Pause} label="已停止" value={String(stopped)} color="text-muted-foreground" />
              <StatCard
                icon={TrendingUp}
                label="总盈亏"
                value={`${totalPnl >= 0 ? '+' : '-'}$${formatCurrency(Math.abs(totalPnl))}`}
                color={totalPnl >= 0 ? 'text-quant-green' : 'text-quant-red'}
              />
            </>
          )}
        </div>

        {/* 工具条 */}
        <div className="flex items-center gap-3 bg-quant-card border border-quant-border rounded-xl px-4 py-2 flex-wrap">
          <span className="font-bold text-sm flex items-center gap-1.5">
            <Layers className="w-4 h-4 text-quant-gold" /> 策略管理
          </span>
          <div className="relative flex-1 min-w-[140px] max-w-xs">
            <Search className="absolute left-2.5 top-1/2 -translate-y-1/2 w-3.5 h-3.5 text-muted-foreground" />
            <input
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              placeholder="搜索名称 / 交易对"
              className="w-full bg-quant-bg border border-quant-border rounded-lg pl-8 pr-3 py-1.5 text-xs focus:outline-none focus:border-quant-gold"
            />
          </div>
          <span className="flex-1" />
          <button
            onClick={() => navigate('/create')}
            className="px-3 py-2 rounded-lg bg-quant-gold text-black text-xs font-medium hover:opacity-90 transition-opacity flex items-center gap-1.5"
          >
            <Plus className="w-3.5 h-3.5" /> 启动策略机器人
          </button>
        </div>

        {/* 状态筛选 */}
        <div className="flex flex-wrap items-center gap-2">
          {STATUS_FILTERS.map((f) => (
            <button
              key={f.key}
              onClick={() => setStatusFilter(f.key)}
              className={cn(
                'px-3 py-1.5 rounded-full text-xs font-medium border transition-colors',
                statusFilter === f.key
                  ? 'bg-quant-gold/10 text-quant-gold border-quant-gold/30'
                  : 'border-quant-border text-muted-foreground hover:text-foreground hover:border-quant-gold/20'
              )}
            >
              {f.label}
              <span className="ml-1.5 text-[10px] opacity-70">{countOf(f.key)}</span>
            </button>
          ))}
        </div>

        {/* 策略列表：按分类分组，点击分类头弹出该分类使用清单 */}
        <SectionCard
          title="策略列表"
          headerAction={
            <span className="text-xs text-muted-foreground">
              {groups.length} 类 · {filtered.length} 个
            </span>
          }
        >
          {isLoading ? (
            <div className="space-y-2">
              {Array.from({ length: 4 }).map((_, i) => (
                <Skeleton key={i} variant="rect" height={44} />
              ))}
            </div>
          ) : list.length === 0 ? (
            <EmptyState
              icon={<Layers className="w-8 h-8" />}
              title="暂无策略"
              description="前往 指标IDE 创建你的第一个策略"
              actionLabel="前往 指标IDE"
              onAction={() => navigate('/indicator-ide')}
            />
          ) : filtered.length === 0 ? (
            <EmptyState title="没有匹配的策略" description="换个关键词或切换状态筛选试试" />
          ) : (
            <div className="space-y-3">
              {groups.map((g) => (
                <button
                  key={g.key}
                  onClick={() => setDetailKey(g.key)}
                  className="w-full flex items-center gap-3 px-4 py-3 rounded-xl border border-quant-border bg-quant-bg/30 hover:bg-quant-bg/40 transition-colors text-left"
                >
                  <span className="text-sm font-semibold truncate">{g.label}</span>
                  <span className="text-[10px] text-muted-foreground shrink-0">{g.items.length} 个机器人</span>
                  {g.running > 0 && (
                    <span className="text-[10px] text-quant-green shrink-0">运行中 {g.running}</span>
                  )}
                </button>
              ))}
            </div>
          )}
        </SectionCard>
      </div>

      {detailGroup && (
        <StrategyUsageModal
          group={detailGroup}
          busyId={actionLoadingId}
          onClose={() => setDetailKey(null)}
          onOpenBot={(id) => navigate(`/bots?bot=${id}`)}
          onEdit={(s) => navigate(`/create?market=${s.market_type === 'spot' ? 'spot' : 'contract'}&id=${s.id}`)}
          onToggle={handleToggle}
          onDelete={handleDelete}
        />
      )}
    </div>
  )
}

/* ═══════════════════════════════════════════════════════════════
   分类分组：指标优先（indicator_name / open_indicator / config_json.open_indicator），
   缺失时回退策略类型。点击分类头弹出该分类的使用清单弹窗。
   ═══════════════════════════════════════════════════════════════ */
function configOpenIndicator(s: StrategyItem): string {
  try {
    const c = JSON.parse(s.config_json || '{}') as Record<string, unknown>
    return typeof c.open_indicator === 'string' ? c.open_indicator : ''
  } catch {
    return ''
  }
}

function indicatorOf(s: StrategyItem): string {
  return s.indicator_name || s.open_indicator || configOpenIndicator(s) || ''
}

function groupKey(s: StrategyItem): string {
  return (indicatorOf(s) || s.strategy_type || s.type || 'uncategorized').toLowerCase()
}

function groupLabel(s: StrategyItem): string {
  const ind = indicatorOf(s)
  if (ind) return `${ind.toUpperCase()} 策略`
  return s.strategy_type || s.type || '未分类'
}

function dirLabel(d?: string): string {
  return d === 'long' ? '做多' : d === 'short' ? '做空' : d === 'both' || d === 'dual' ? '双向' : '-'
}

interface StrategyGroup {
  key: string
  label: string
  items: StrategyItem[]
}

function StrategyUsageModal({
  group,
  busyId,
  onClose,
  onOpenBot,
  onEdit,
  onToggle,
  onDelete,
}: {
  group: StrategyGroup
  busyId: string | null
  onClose: () => void
  onOpenBot: (id: string) => void
  onEdit: (s: StrategyItem) => void
  onToggle: (s: StrategyItem) => void
  onDelete: (s: StrategyItem) => void
}) {
  const peers = group.items
  const runningCount = peers.filter((p) => p.status === 'running').length
  const first = peers[0]
  const indicator = first ? first.indicator_name || configOpenIndicator(first) : ''
  const typeLabel = first?.strategy_type || first?.type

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
        className="w-full max-w-2xl max-h-[90vh] flex flex-col rounded-2xl border border-quant-border bg-quant-card shadow-2xl overflow-hidden"
        onClick={(e) => e.stopPropagation()}
      >
        <div className="flex items-center justify-between px-6 py-4 border-b border-quant-border shrink-0">
          <div className="min-w-0">
            <h3 className="text-sm font-bold truncate">{group.label}</h3>
            <p className="text-[10px] text-muted-foreground mt-0.5">
              使用同一策略的机器人 {peers.length} 个 · 运行中 {runningCount} 个
            </p>
          </div>
          <button
            onClick={onClose}
            aria-label="关闭"
            className="w-8 h-8 rounded-lg border border-quant-border flex items-center justify-center text-muted-foreground hover:text-foreground hover:border-quant-gold/30 transition-colors shrink-0"
          >
            <X className="w-4 h-4" />
          </button>
        </div>

        <div className="flex-1 overflow-y-auto p-5 space-y-3">
          {/* 归属标签 */}
          <div className="flex flex-wrap gap-2">
            {typeLabel && (
              <span className="inline-flex items-center px-2 py-1 rounded-md bg-quant-bg-tertiary border border-quant-border text-[10px] text-muted-foreground">
                类型：{typeLabel}
              </span>
            )}
            {indicator && (
              <span className="inline-flex items-center px-2 py-1 rounded-md bg-quant-bg-tertiary border border-quant-border text-[10px] text-muted-foreground">
                指标：{indicator}
              </span>
            )}
          </div>

          {/* 同类实例清单 */}
          <div className="space-y-2">
            {peers.map((p) => {
              const busy = busyId === p.id
              const pnl = p.total_pnl ?? 0
              return (
                <div
                  key={p.id}
                  className="flex items-center justify-between gap-3 px-3 py-2.5 rounded-lg bg-quant-bg-tertiary border border-quant-border hover:border-quant-gold/30 transition-colors"
                >
                  <button
                    onClick={() => onOpenBot(p.id)}
                    className="flex items-center gap-3 min-w-0 flex-1 text-left"
                  >
                    <span className={cn('w-2 h-2 rounded-full shrink-0', getStatusDot(p.status))} />
                    <div className="min-w-0">
                      <div className="text-xs font-medium truncate">{p.name || p.strategy_name}</div>
                      <div className="text-[10px] text-muted-foreground truncate">
                        {p.symbol || '-'} · {p.timeframe || '-'} · {dirLabel(p.trade_direction || p.direction)}
                      </div>
                    </div>
                  </button>
                  <div className="flex items-center gap-2 shrink-0">
                    <div className="text-right w-24">
                      <div
                        className={cn(
                          'text-xs font-mono',
                          p.total_pnl != null ? (pnl >= 0 ? 'text-quant-green' : 'text-quant-red') : 'text-muted-foreground'
                        )}
                      >
                        {p.total_pnl != null ? `${pnl >= 0 ? '+' : '-'}$${formatCurrency(Math.abs(pnl))}` : '-'}
                      </div>
                      {p.total_pnl_percent != null && (
                        <div
                          className={cn(
                            'text-[10px] font-mono',
                            p.total_pnl_percent >= 0 ? 'text-quant-green/70' : 'text-quant-red/70'
                          )}
                        >
                          {formatPercent(p.total_pnl_percent)}
                        </div>
                      )}
                    </div>
                    <button
                      onClick={() => onOpenBot(p.id)}
                      title="在机器人中心查看运行"
                      aria-label={`在机器人中心查看 ${p.name}`}
                      className="shrink-0 rounded transition-opacity hover:opacity-75"
                    >
                      <StatusBadge status={p.status} />
                    </button>
                    <div className="flex items-center gap-0.5">
                      <button
                        onClick={() => onEdit(p)}
                        disabled={busy}
                        title="编辑参数"
                        aria-label={`编辑 ${p.name}`}
                        className="p-1.5 rounded text-muted-foreground hover:text-quant-gold hover:bg-white/5 disabled:opacity-40 transition-colors"
                      >
                        <Pencil className="w-3.5 h-3.5" />
                      </button>
                      {p.status === 'running' ? (
                        <button
                          onClick={() => onToggle(p)}
                          disabled={busy}
                          title="停止"
                          aria-label="停止"
                          className="p-1.5 rounded text-muted-foreground hover:text-quant-gold hover:bg-white/5 disabled:opacity-40 transition-colors"
                        >
                          <Pause className="w-3.5 h-3.5" />
                        </button>
                      ) : (
                        <button
                          onClick={() => onToggle(p)}
                          disabled={busy}
                          title="启动"
                          aria-label="启动"
                          className="p-1.5 rounded text-muted-foreground hover:text-quant-green hover:bg-white/5 disabled:opacity-40 transition-colors"
                        >
                          <Play className="w-3.5 h-3.5" />
                        </button>
                      )}
                      <button
                        onClick={() => onDelete(p)}
                        disabled={busy}
                        title="删除"
                        aria-label="删除"
                        className="p-1.5 rounded text-muted-foreground hover:text-quant-red hover:bg-white/5 disabled:opacity-40 transition-colors"
                      >
                        <Trash2 className="w-3.5 h-3.5" />
                      </button>
                    </div>
                  </div>
                </div>
              )
            })}
          </div>

          <p className="text-[10px] text-muted-foreground leading-relaxed">
            口径：按相同策略类型 / 开仓指标聚合；网格、DCA 定投、分层马丁、AI 机器人等独立类型不在本列表内。点击机器人可前往机器人中心查看运行详情。
          </p>
        </div>
      </div>
    </div>
  )
}

function StatCard({
  icon: Icon,
  label,
  value,
  color,
}: {
  icon: React.ComponentType<{ className?: string }>
  label: string
  value: string
  color?: string
}) {
  return (
    <div className="rounded-xl border border-quant-border bg-quant-card p-4 flex items-center gap-3">
      <div className="w-10 h-10 rounded-lg bg-quant-bg-tertiary flex items-center justify-center text-quant-gold">
        <Icon className="w-5 h-5" />
      </div>
      <div>
        <div className={cn('text-lg font-bold', color || 'text-foreground')}>{value}</div>
        <div className="text-[11px] text-muted-foreground">{label}</div>
      </div>
    </div>
  )
}
