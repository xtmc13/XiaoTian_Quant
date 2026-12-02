import { useCallback, useEffect, useMemo, useState } from 'react'
import { PageHeader } from '@/components/ui/PageHeader'
import { SectionCard } from '@/components/ui/SectionCard'
import { api } from '@/lib/api'
import { cn } from '@/lib/utils'
import { Anchor, RefreshCw, Play, Pause, X, Wallet, Activity } from 'lucide-react'

/* ── 类型（与后端 dipbot.Config / Position / Entry / Event / Stats 对齐）── */
interface DipConfig {
  enabled: boolean
  dry_run: boolean
  symbols: string[]
  interval: string
  budget_per_symbol: number
  max_positions: number
  ladder_pcts: number[]
  order_ttl_min: number
  cooldown_min: number
  max_entries_per_day: number
  scan_interval_sec: number
  tp1_pct: number
  tp2_pct: number
  tp1_ratio: number
  stop_pct: number
  trail_start_pct: number
  trail_callback_pct: number
  max_hold_hours: number
  dd_pct: number
  rsi_max: number
  vol_mult: number
  min_score: number
  require_above_ema: boolean
  fee_pct: number
  use_atr: boolean
  ladder_atr: number[]
  stop_atr: number
  tp1_atr: number
  tp2_atr: number
  trail_start_atr: number
  trail_cb_atr: number
  adx_max: number
  bounce_confirm: boolean
  trend_entries: boolean
  ema_fast: number
  ema_slow: number
  auto_symbols: boolean
  auto_symbols_top: number
  auto_min_depth_usdt?: number
  auto_max_zero_vol?: number
  auto_exclude?: string[]
  auto_min_change_pct?: number
  auto_max_change_pct?: number
  auto_max_ext_atr?: number
  auto_min_vol_surge?: number
  auto_pin?: string[]
}

interface DipPosition {
  symbol: string
  qty: number
  avg_price: number
  cost: number
  price: number
  pnl_pct: number
  tp1_done: boolean
  high_water: number
  realized: number
  opened_at: string
}

interface DipEntry {
  id: string
  symbol: string
  price: number
  qty: number
  status: string
  created_at: string
  expires_at: string
  dry_run: boolean
}

interface DipEvent {
  ts: string
  level: string
  symbol: string
  message: string
}

interface DipSignal {
  symbol: string
  price: number
  rsi: number
  dd: number
  vol_mult: number
  adx?: number
  uptrend?: boolean
  score: number
  reasons: string[]
  eligible: boolean
  skip: string
}

interface DipStats {
  open_count: number
  invested: number
  market_value: number
  unrealized: number
  realized_total: number
  realized_30d: number
  closed_count: number
  win_rate: number
  today_entries: number
}

interface DipSymbolPool {
  source: string
  symbols: string[]
  updated_at: string
  note: string
}

interface DipState {
  config: DipConfig
  symbol_pool?: DipSymbolPool
  positions: DipPosition[]
  entries: DipEntry[]
  scan: DipSignal[]
  events: DipEvent[]
  stats: DipStats
}

interface DipTFView {
  tf: string
  trend: string
  above_slow: boolean
  slope_pct: number
  rsi: number
  atr_pct: number
  vol_ratio: number
  pos_in_range: number
  change_pct: number
  swing_high: number
  swing_low: number
  note: string
}

interface DipPerception {
  symbol: string
  price: number
  tf: Record<string, DipTFView>
  structure: string
  regime: string
  support: number
  resistance: number
  support_dist_pct: number
  resistance_dist_pct: number
  vol_state: string
  btc_state: string
  verdict: string
  summary: string
  updated_at: string
}

const inputCls =
  'w-full bg-quant-bg border border-quant-border rounded-lg px-3 py-2 text-xs focus:outline-none focus:border-quant-gold/50'

const trendCls = (t?: string) =>
  t === '上升'
    ? 'text-emerald-400'
    : t === '下降'
      ? 'text-red-400'
      : t === '瀑布'
        ? 'text-red-400 font-semibold'
        : 'text-muted-foreground'

const verdictCls = (v?: string) =>
  v === '可候选' ? 'text-emerald-400' : v === '禁止' ? 'text-red-400' : 'text-amber-400'

function fmt(v: number, d = 2) {
  return Number.isFinite(v) ? v.toFixed(d) : '--'
}

function NumField({
  label,
  hint,
  value,
  onChange,
  step = 1,
  min,
  max,
  disabled,
}: {
  label: string
  hint?: string
  value: number
  onChange: (v: number) => void
  step?: number
  min?: number
  max?: number
  disabled?: boolean
}) {
  return (
    <div>
      <label className="text-[11px] text-muted-foreground mb-1.5 block">{label}</label>
      <input
        type="number"
        step={step}
        min={min}
        max={max}
        value={value}
        disabled={disabled}
        onChange={(e) => onChange(Number(e.target.value))}
        className={cn(inputCls, disabled && 'opacity-40')}
      />
      {hint && <div className="text-[10px] text-muted-foreground mt-1">{hint}</div>}
    </div>
  )
}

export function BotsDip() {
  const [data, setData] = useState<DipState | null>(null)
  const [draft, setDraft] = useState<DipConfig | null>(null)
  const [loading, setLoading] = useState(true)
  const [busy, setBusy] = useState('')
  const [err, setErr] = useState('')
  const [perc, setPerc] = useState<DipPerception[]>([])

  const load = useCallback(async () => {
    try {
      const resp: any = await api.get('/dip-bot/state')
      const d: DipState = resp?.data?.data ?? resp?.data ?? resp
      setData(d)
      setDraft((prev) => prev ?? d.config)
      setErr('')
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e))
    } finally {
      setLoading(false)
    }
  }, [])

  const loadPerc = useCallback(async () => {
    try {
      const resp: any = await api.get('/dip-bot/perception')
      const d = resp?.data?.data ?? resp?.data ?? resp
      setPerc(d?.perception ?? [])
    } catch {
      /* 感知层失败不影响主页面 */
    }
  }, [])

  useEffect(() => {
    load()
    loadPerc()
    const t = setInterval(load, 15000)
    const t2 = setInterval(loadPerc, 60000)
    return () => {
      clearInterval(t)
      clearInterval(t2)
    }
  }, [load, loadPerc])

  const dirty = useMemo(() => {
    if (!data || !draft) return false
    return JSON.stringify(data.config) !== JSON.stringify(draft)
  }, [data, draft])

  const patch = (p: Partial<DipConfig>) => setDraft((prev) => (prev ? { ...prev, ...p } : prev))

  const save = async (extra?: Partial<DipConfig>) => {
    if (!draft) return
    const cfg = { ...draft, ...(extra ?? {}) }
    setBusy('save')
    try {
      await api.put('/dip-bot/config', { config: cfg })
      setDraft(cfg)
      await load()
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy('')
    }
  }

  const scanNow = async () => {
    setBusy('scan')
    try {
      await api.post('/dip-bot/scan')
      await load()
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy('')
    }
  }

  const closePos = async (symbol: string) => {
    setBusy('close:' + symbol)
    try {
      await api.post('/dip-bot/close', { symbol })
      await load()
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy('')
    }
  }

  const cfg = draft
  const stats = data?.stats

  return (
    <div className="h-full overflow-y-auto p-5">
      <div className="mx-auto max-w-[1500px] space-y-5">
        <PageHeader
          title="现货抄底机器人"
          subtitle="只做现货、只做多：恐慌回撤里挂 maker 阶梯接针，分批止盈 + 移动止盈 + 硬止损"
          icon={<Anchor className="w-5 h-5" />}
        />

        {/* 状态条 */}
        <div className="flex flex-wrap items-center gap-2">
          <span
            className={cn(
              'px-2.5 py-1 rounded-full text-[11px] border',
              cfg?.enabled
                ? 'border-emerald-500/40 text-emerald-400 bg-emerald-500/10'
                : 'border-quant-border text-muted-foreground'
            )}
          >
            {cfg?.enabled ? '运行中' : '已暂停'}
          </span>
          <span
            className={cn(
              'px-2.5 py-1 rounded-full text-[11px] border',
              cfg?.dry_run ? 'border-quant-gold/40 text-quant-gold' : 'border-red-500/40 text-red-400'
            )}
          >
            {cfg?.dry_run ? '模拟盘（不下真单）' : '实盘（真实资金）'}
          </span>
          <span className="text-[11px] text-muted-foreground">
            周期 {cfg?.interval} · 今日开仓 {stats?.today_entries ?? 0}/{cfg?.max_entries_per_day}
          </span>
          <span className="ml-auto flex gap-2">
            <button
              onClick={scanNow}
              disabled={busy !== ''}
              className="px-3 py-1.5 rounded-lg text-xs border border-quant-border hover:border-quant-gold/40 flex items-center gap-1.5"
            >
              <RefreshCw className={cn('w-3 h-3', busy === 'scan' && 'animate-spin')} /> 立即扫描
            </button>
            <button
              onClick={() => save({ enabled: !cfg?.enabled })}
              disabled={busy !== '' || !cfg}
              className={cn(
                'px-3 py-1.5 rounded-lg text-xs flex items-center gap-1.5',
                cfg?.enabled ? 'bg-red-500/15 text-red-400' : 'bg-quant-gold text-white'
              )}
            >
              {cfg?.enabled ? <Pause className="w-3 h-3" /> : <Play className="w-3 h-3" />}
              {cfg?.enabled ? '暂停' : '启动'}
            </button>
          </span>
        </div>

        {err && <div className="text-[11px] text-red-400 border border-red-500/30 rounded-lg px-3 py-2">{err}</div>}

        {/* 统计卡 */}
        <div className="grid grid-cols-2 md:grid-cols-6 gap-3">
          {[
            { label: '持仓数', value: `${stats?.open_count ?? 0}/${cfg?.max_positions ?? 0}` },
            { label: '已投入', value: `$${fmt(stats?.invested ?? 0)}` },
            { label: '持仓市值', value: `$${fmt(stats?.market_value ?? 0)}` },
            { label: '已实现(30d)', value: `$${fmt(stats?.realized_30d ?? 0)}` },
            { label: '累计已实现', value: `$${fmt(stats?.realized_total ?? 0)}` },
            { label: '胜率', value: `${fmt(stats?.win_rate ?? 0, 0)}%` },
          ].map((s) => (
            <div key={s.label} className="rounded-lg border border-quant-border bg-quant-bg-secondary px-3 py-2.5">
              <div className="text-[10px] text-muted-foreground">{s.label}</div>
              <div className="text-sm font-semibold mt-0.5">{s.value}</div>
            </div>
          ))}
        </div>

        {/* 配置 */}
        <SectionCard
          title="策略参数"
          headerAction={
            <button
              onClick={() => save()}
              disabled={!dirty || busy !== ''}
              className={cn(
                'px-3 py-1.5 rounded-lg text-xs',
                dirty ? 'bg-quant-gold text-white' : 'bg-quant-bg border border-quant-border text-muted-foreground'
              )}
            >
              {busy === 'save' ? '保存中…' : dirty ? '保存参数' : '已保存'}
            </button>
          }
        >
          {!cfg ? (
            <div className="text-xs text-muted-foreground">{loading ? '加载中…' : '无配置'}</div>
          ) : (
            <div className="space-y-4">
              <div className="flex flex-wrap items-center gap-5">
                <label className="flex items-center gap-2 text-xs text-muted-foreground">
                  <input
                    type="checkbox"
                    checked={cfg.enabled}
                    onChange={(e) => patch({ enabled: e.target.checked })}
                    className="rounded"
                  />
                  启用机器人
                </label>
                <label className="flex items-center gap-2 text-xs text-muted-foreground">
                  <input
                    type="checkbox"
                    checked={cfg.dry_run}
                    onChange={(e) => patch({ dry_run: e.target.checked })}
                    className="rounded"
                  />
                  模拟盘（关闭即真实下单）
                </label>
                <label className="flex items-center gap-2 text-xs text-muted-foreground">
                  <input
                    type="checkbox"
                    checked={cfg.require_above_ema}
                    onChange={(e) => patch({ require_above_ema: e.target.checked })}
                    className="rounded"
                  />
                  只在 EMA200 上方抄底
                </label>
                <label className="flex items-center gap-2 text-xs text-quant-gold">
                  <input
                    type="checkbox"
                    checked={cfg.use_atr}
                    onChange={(e) => patch({ use_atr: e.target.checked })}
                    className="rounded"
                  />
                  ATR 定档（推荐）
                </label>
                <label className="flex items-center gap-2 text-xs text-muted-foreground">
                  <input
                    type="checkbox"
                    checked={cfg.bounce_confirm}
                    onChange={(e) => patch({ bounce_confirm: e.target.checked })}
                    className="rounded"
                  />
                  要求反弹确认（不接飞刀）
                </label>
                <label className="flex items-center gap-2 text-xs text-quant-gold">
                  <input
                    type="checkbox"
                    checked={cfg.trend_entries}
                    onChange={(e) => patch({ trend_entries: e.target.checked })}
                    className="rounded"
                  />
                  多头结构也接（EMA{cfg.ema_fast} 在 EMA{cfg.ema_slow} 上方，强趋势不挡）
                </label>
              </div>

              <div>
                <div className="flex items-center justify-between mb-1.5">
                  <label className="text-[11px] text-muted-foreground block">
                    币种（逗号分隔，现货 USDT 交易对）
                  </label>
                  <label className="flex items-center gap-2 text-xs text-quant-gold">
                    <input
                      type="checkbox"
                      checked={cfg.auto_symbols}
                      onChange={(e) => patch({ auto_symbols: e.target.checked })}
                      className="rounded"
                    />
                    自动选币（跟随项目选币器）
                  </label>
                </div>
                {cfg.auto_symbols && (
                  <div className="flex items-center gap-2 mb-2 text-[11px]">
                    <span className="text-muted-foreground">取前</span>
                    <input
                      type="number"
                      min={1}
                      max={50}
                      value={cfg.auto_symbols_top}
                      onChange={(e) => patch({ auto_symbols_top: Number(e.target.value) })}
                      className="w-16 bg-quant-bg border border-quant-border rounded-lg px-2 py-1 text-xs focus:outline-none focus:border-quant-gold/50"
                    />
                    <span className="text-muted-foreground">个</span>
                    <span className="text-muted-foreground">|</span>
                    <span className="text-quant-gold">
                      当前币池 {data?.symbol_pool?.source === 'auto' ? '自动' : data?.symbol_pool?.source === 'auto-fallback' ? '已回退手写' : '手写'}：
                      {(data?.symbol_pool?.symbols ?? cfg.symbols ?? []).map((x) => x.replace('USDT', '')).join(' / ') || '—'}
                    </span>
                    <button
                      type="button"
                      disabled={busy === 'reselect'}
                      onClick={async () => {
                        setBusy('reselect')
                        try {
                          await api.post('/dip-bot/reselect')
                          await load()
                          await loadPerc()
                        } catch (e) {
                          setErr(e instanceof Error ? e.message : String(e))
                        } finally {
                          setBusy('')
                        }
                      }}
                      className="ml-1 px-2 py-0.5 rounded border border-quant-border text-quant-gold hover:border-quant-gold/60 disabled:opacity-40"
                    >
                      {busy === 'reselect' ? '选币中…' : '立即重选'}
                    </button>
                    {data?.symbol_pool?.note && (
                      <span className="text-red-400">{data.symbol_pool.note}</span>
                    )}
                    <span className="text-muted-foreground">盘口≥</span>
                    <input
                      type="number"
                      min={0}
                      step={1000}
                      value={cfg.auto_min_depth_usdt ?? 10000}
                      onChange={(e) => patch({ auto_min_depth_usdt: Number(e.target.value) })}
                      className="w-20 bg-quant-bg border border-quant-border rounded-lg px-2 py-1 text-xs"
                    />
                    <span className="text-muted-foreground">U · 零成交≤</span>
                    <input
                      type="number"
                      min={0}
                      max={1}
                      step={0.05}
                      value={cfg.auto_max_zero_vol ?? 0.25}
                      onChange={(e) => patch({ auto_max_zero_vol: Number(e.target.value) })}
                      className="w-16 bg-quant-bg border border-quant-border rounded-lg px-2 py-1 text-xs"
                    />
                  </div>
                )}
                <textarea
                  rows={2}
                  value={(cfg.symbols ?? []).join(', ')}
                  onChange={(e) =>
                    patch({
                      symbols: e.target.value
                        .split(/[,，\s]+/)
                        .map((s) => s.trim().toUpperCase())
                        .filter(Boolean),
                    })
                  }
                  disabled={cfg.auto_symbols}
                  className={cn(inputCls, 'font-mono', cfg.auto_symbols && 'opacity-40')}
                />
                {cfg.auto_symbols && (
                  <>
                    <div className="text-[10px] text-muted-foreground mt-1">
                      自动模式下手写名单只做兜底：选币器取不到名单时才会用它。
                    </div>
                    <div className="grid grid-cols-2 gap-2 mt-2">
                      <div>
                        <label className="text-[11px] text-muted-foreground mb-1 block">24h涨幅下限%</label>
                        <input
                          type="number"
                          step="0.5"
                          value={cfg.auto_min_change_pct ?? 3}
                          onChange={(e) => patch({ auto_min_change_pct: Number(e.target.value) })}
                          className={inputCls}
                        />
                      </div>
                      <div>
                        <label className="text-[11px] text-muted-foreground mb-1 block">24h涨幅上限%</label>
                        <input
                          type="number"
                          step="1"
                          value={cfg.auto_max_change_pct ?? 45}
                          onChange={(e) => patch({ auto_max_change_pct: Number(e.target.value) })}
                          className={inputCls}
                        />
                      </div>
                      <div>
                        <label className="text-[11px] text-muted-foreground mb-1 block">距EMA20上限（ATR）</label>
                        <input
                          type="number"
                          step="0.5"
                          value={cfg.auto_max_ext_atr ?? 3}
                          onChange={(e) => patch({ auto_max_ext_atr: Number(e.target.value) })}
                          className={inputCls}
                        />
                      </div>
                      <div>
                        <label className="text-[11px] text-muted-foreground mb-1 block">量能倍数下限</label>
                        <input
                          type="number"
                          step="0.1"
                          value={cfg.auto_min_vol_surge ?? 1.2}
                          onChange={(e) => patch({ auto_min_vol_surge: Number(e.target.value) })}
                          className={inputCls}
                        />
                      </div>
                    </div>
                    <div className="mt-2">
                      <label className="text-[11px] text-muted-foreground mb-1 block">
                        固定必选（不受涨幅带限制·逗号分隔）
                      </label>
                      <input
                        value={(cfg.auto_pin ?? []).join(', ')}
                        onChange={(e) =>
                          patch({
                            auto_pin: e.target.value
                              .split(/[,，\s]+/)
                              .map((x) => x.trim().toUpperCase())
                              .filter(Boolean),
                          })
                        }
                        className={cn(inputCls, 'font-mono')}
                      />
                    </div>
                    <div className="mt-2">
                      <label className="text-[11px] text-muted-foreground mb-1 block">
                        永久排除（基础币，逗号分隔·代币化股票/稳定币）
                      </label>
                      <input
                        value={(cfg.auto_exclude ?? []).join(', ')}
                        onChange={(e) =>
                          patch({
                            auto_exclude: e.target.value
                              .split(/[,，\s]+/)
                              .map((x) => x.trim().toUpperCase())
                              .filter(Boolean),
                          })
                        }
                        className={cn(inputCls, 'font-mono')}
                      />
                    </div>
                  </>
                )}
              </div>

              <div className="grid grid-cols-2 md:grid-cols-4 gap-4">
                <NumField label="单币总预算 (USDT)" value={cfg.budget_per_symbol} onChange={(v) => patch({ budget_per_symbol: v })} min={5} />
                <NumField label="最大同时持仓" value={cfg.max_positions} onChange={(v) => patch({ max_positions: v })} min={1} max={20} />
                <div>
                  <label className="text-[11px] text-muted-foreground mb-1.5 block">阶梯跌幅 %（逗号分隔）</label>
                  <input
                    value={(cfg.ladder_pcts ?? []).join(', ')}
                    onChange={(e) =>
                      patch({
                        ladder_pcts: e.target.value
                          .split(/[,，\s]+/)
                          .map((x) => Number(x))
                          .filter((x) => Number.isFinite(x) && x >= 0),
                      })
                    }
                    className={inputCls}
                  />
                  <div className="text-[10px] text-muted-foreground mt-1">预算按档数均分，各档挂限价买单</div>
                </div>
                <NumField label="挂单有效 (分钟)" value={cfg.order_ttl_min} onChange={(v) => patch({ order_ttl_min: v })} min={5} />
                <NumField label="同币冷静期 (分钟)" value={cfg.cooldown_min} onChange={(v) => patch({ cooldown_min: v })} min={0} />
                <NumField label="每日开仓上限" value={cfg.max_entries_per_day} onChange={(v) => patch({ max_entries_per_day: v })} min={1} />
                <NumField label="扫描间隔 (秒)" value={cfg.scan_interval_sec} onChange={(v) => patch({ scan_interval_sec: v })} min={30} />
                <NumField label="信号周期" value={parseInt(cfg.interval) || 1} onChange={(v) => patch({ interval: `${Math.max(1, v)}h` })} hint="小时 K 线" />
              </div>

              <div className="text-[10px] uppercase tracking-wide text-muted-foreground pt-1">出场</div>
              <div className="grid grid-cols-2 md:grid-cols-4 gap-4">
                <NumField label="第一止盈 %" value={cfg.tp1_pct} onChange={(v) => patch({ tp1_pct: v })} step={0.1} />
                <NumField label="第二止盈 %" value={cfg.tp2_pct} onChange={(v) => patch({ tp2_pct: v })} step={0.1} />
                <NumField label="第一批卖出比例" value={cfg.tp1_ratio} onChange={(v) => patch({ tp1_ratio: v })} step={0.05} min={0.1} max={0.9} hint="0.5 = 卖一半" />
                <NumField label="硬止损 %" value={cfg.stop_pct} onChange={(v) => patch({ stop_pct: v })} step={0.5} />
                <NumField label="移动止盈启动 %" value={cfg.trail_start_pct} onChange={(v) => patch({ trail_start_pct: v })} step={0.1} />
                <NumField label="移动回撤 %" value={cfg.trail_callback_pct} onChange={(v) => patch({ trail_callback_pct: v })} step={0.1} />
                <NumField label="最长持有 (小时)" value={cfg.max_hold_hours} onChange={(v) => patch({ max_hold_hours: v })} min={1} />
                <NumField label="单边费率 %" value={cfg.fee_pct * 100} onChange={(v) => patch({ fee_pct: v / 100 })} step={0.01} hint="0.1 = 10bp" />
              </div>

              <div className="grid grid-cols-2 md:grid-cols-4 gap-4">
                <NumField label="止损 = 均价 − k×ATR" value={cfg.stop_atr} onChange={(v) => patch({ stop_atr: v })} step={0.1} disabled={!cfg.use_atr} />
                <NumField label="第一止盈 = +k×ATR" value={cfg.tp1_atr} onChange={(v) => patch({ tp1_atr: v })} step={0.1} disabled={!cfg.use_atr} />
                <NumField label="第二止盈 = +k×ATR" value={cfg.tp2_atr} onChange={(v) => patch({ tp2_atr: v })} step={0.1} disabled={!cfg.use_atr} />
                <div>
                  <label className="text-[11px] text-muted-foreground mb-1.5 block">ATR 阶梯（向下 k×ATR）</label>
                  <input
                    value={(cfg.ladder_atr ?? []).join(', ')}
                    onChange={(e) =>
                      patch({
                        ladder_atr: e.target.value
                          .split(/[,，\s]+/)
                          .map((x) => Number(x))
                          .filter((x) => Number.isFinite(x)),
                      })
                    }
                    disabled={!cfg.use_atr}
                    className={cn(inputCls, !cfg.use_atr && 'opacity-40')}
                  />
                </div>
                <NumField label="移动止盈启动 ×ATR" value={cfg.trail_start_atr} onChange={(v) => patch({ trail_start_atr: v })} step={0.1} disabled={!cfg.use_atr} />
                <NumField label="移动止盈回撤 ×ATR" value={cfg.trail_cb_atr} onChange={(v) => patch({ trail_cb_atr: v })} step={0.1} disabled={!cfg.use_atr} />
                <NumField label="ADX 上限（0=关）" value={cfg.adx_max} onChange={(v) => patch({ adx_max: v })} min={0} max={60} hint="高于它即强趋势；开了「多头结构也接」时，EMA 多头仍放行" />
                <NumField label="结构快线 EMA" value={cfg.ema_fast} onChange={(v) => patch({ ema_fast: v })} min={10} max={100} disabled={!cfg.trend_entries} />
                <NumField label="结构慢线 EMA" value={cfg.ema_slow} onChange={(v) => patch({ ema_slow: v })} min={100} max={300} disabled={!cfg.trend_entries} />
              </div>

              <div className="text-[10px] uppercase tracking-wide text-muted-foreground pt-1">抄底触发（评分制）</div>
              <div className="grid grid-cols-2 md:grid-cols-4 gap-4">
                <NumField label="距 24 根高点回撤 %" value={cfg.dd_pct} onChange={(v) => patch({ dd_pct: v })} step={0.5} />
                <NumField label="RSI 上限" value={cfg.rsi_max} onChange={(v) => patch({ rsi_max: v })} min={5} max={50} />
                <NumField label="放量倍数" value={cfg.vol_mult} onChange={(v) => patch({ vol_mult: v })} step={0.1} />
                <NumField label="最低评分 (1-4)" value={cfg.min_score} onChange={(v) => patch({ min_score: v })} min={1} max={4} hint="回撤/破下轨/RSI/放量 各 1 分" />
              </div>
            </div>
          )}
        </SectionCard>

        {/* 持仓 */}
        <SectionCard title={`持仓（${data?.positions.length ?? 0}）`}>
          {!data?.positions.length ? (
            <div className="text-xs text-muted-foreground flex items-center gap-2">
              <Wallet className="w-3.5 h-3.5" /> 当前空仓，等待接针
            </div>
          ) : (
            <div className="overflow-x-auto">
              <table className="w-full text-xs">
                <thead className="text-muted-foreground">
                  <tr className="border-b border-quant-border">
                    <th className="text-left py-2">币种</th>
                    <th className="text-right">数量</th>
                    <th className="text-right">均价</th>
                    <th className="text-right">现价</th>
                    <th className="text-right">浮动</th>
                    <th className="text-right">成本</th>
                    <th className="text-center">TP1</th>
                    <th className="text-right">开仓时间</th>
                    <th className="text-right">操作</th>
                  </tr>
                </thead>
                <tbody>
                  {data.positions.map((p) => (
                    <tr key={p.symbol} className="border-b border-quant-border/50">
                      <td className="py-2 font-medium">{p.symbol}</td>
                      <td className="text-right">{p.qty.toFixed(6)}</td>
                      <td className="text-right">{p.avg_price.toFixed(6)}</td>
                      <td className="text-right">{p.price.toFixed(6)}</td>
                      <td className={cn('text-right font-medium', p.pnl_pct >= 0 ? 'text-emerald-400' : 'text-red-400')}>
                        {p.pnl_pct >= 0 ? '+' : ''}
                        {p.pnl_pct.toFixed(2)}%
                      </td>
                      <td className="text-right">${p.cost.toFixed(2)}</td>
                      <td className="text-center">{p.tp1_done ? '已止盈' : '—'}</td>
                      <td className="text-right text-muted-foreground">{new Date(p.opened_at).toLocaleString()}</td>
                      <td className="text-right">
                        <button
                          onClick={() => closePos(p.symbol)}
                          disabled={busy !== ''}
                          className="px-2 py-1 rounded border border-quant-border text-[11px] hover:border-red-500/50 hover:text-red-400"
                        >
                          市价清仓
                        </button>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </SectionCard>

        <div className="grid grid-cols-1 xl:grid-cols-2 gap-5">
          {/* 挂单 */}
          <SectionCard title={`挂单（${data?.entries.length ?? 0}）`}>
            {!data?.entries.length ? (
              <div className="text-xs text-muted-foreground">无待成交挂单</div>
            ) : (
              <table className="w-full text-xs">
                <thead className="text-muted-foreground">
                  <tr className="border-b border-quant-border">
                    <th className="text-left py-2">币种</th>
                    <th className="text-right">挂单价</th>
                    <th className="text-right">数量</th>
                    <th className="text-right">名义</th>
                    <th className="text-right">到期</th>
                  </tr>
                </thead>
                <tbody>
                  {data.entries.map((e) => (
                    <tr key={e.id} className="border-b border-quant-border/50">
                      <td className="py-2">{e.symbol}</td>
                      <td className="text-right">{e.price.toFixed(6)}</td>
                      <td className="text-right">{e.qty.toFixed(6)}</td>
                      <td className="text-right">${(e.price * e.qty).toFixed(2)}</td>
                      <td className="text-right text-muted-foreground">
                        {new Date(e.expires_at).toLocaleTimeString()}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
          </SectionCard>

          {/* 事件 */}
          <SectionCard title="事件流">
            <div className="max-h-72 overflow-y-auto space-y-1.5">
              {!data?.events.length && <div className="text-xs text-muted-foreground">暂无事件</div>}
              {data?.events.map((e, i) => (
                <div key={i} className="flex gap-2 text-[11px]">
                  <span className="text-muted-foreground shrink-0">{new Date(e.ts).toLocaleTimeString()}</span>
                  <span
                    className={cn(
                      'shrink-0',
                      e.level === 'error' ? 'text-red-400' : e.level === 'trade' ? 'text-emerald-400' : 'text-quant-gold'
                    )}
                  >
                    [{e.level}]
                  </span>
                  <span className="text-muted-foreground">{e.symbol}</span>
                  <span>{e.message}</span>
                </div>
              ))}
            </div>
          </SectionCard>
        </div>

        {/* 感知层 */}
        <SectionCard
          title="盘面感知（本地分析）"
          headerAction={
            <span className="text-[11px] text-muted-foreground">
              15m / 1h / 4h 结构 · 关键位 · 量能 · BTC 联动 · 60s 刷新
            </span>
          }
        >
          <div className="overflow-x-auto">
            <table className="w-full text-xs">
              <thead className="text-muted-foreground">
                <tr className="border-b border-quant-border">
                  <th className="text-left py-2">币种</th>
                  <th className="text-center">15m</th>
                  <th className="text-center">1h</th>
                  <th className="text-center">4h</th>
                  <th className="text-left pl-3">结构</th>
                  <th className="text-right">支撑</th>
                  <th className="text-right">压力</th>
                  <th className="text-center pl-3">量能</th>
                  <th className="text-left pl-3">BTC</th>
                  <th className="text-left pl-3">结论</th>
                </tr>
              </thead>
              <tbody>
                {perc.length === 0 && (
                  <tr>
                    <td colSpan={10} className="py-3 text-muted-foreground">
                      正在拉取多周期数据…
                    </td>
                  </tr>
                )}
                {perc.map((p) => (
                  <tr key={p.symbol} className="border-b border-quant-border/50" title={p.summary}>
                    <td className="py-2 font-medium">{p.symbol.replace('USDT', '')}</td>
                    <td className={cn('text-center', trendCls(p.tf?.['15m']?.trend))}>{p.tf?.['15m']?.trend ?? '--'}</td>
                    <td className={cn('text-center', trendCls(p.tf?.['1h']?.trend))}>{p.tf?.['1h']?.trend ?? '--'}</td>
                    <td className={cn('text-center', trendCls(p.tf?.['4h']?.trend))}>{p.tf?.['4h']?.trend ?? '--'}</td>
                    <td className="pl-3 text-muted-foreground">{p.structure}</td>
                    <td className="text-right">
                      {fmt(p.support, 4)}
                      <span className="text-[10px] text-muted-foreground"> {p.support_dist_pct >= 0 ? '+' : ''}{fmt(p.support_dist_pct, 1)}%</span>
                    </td>
                    <td className="text-right">
                      {fmt(p.resistance, 4)}
                      <span className="text-[10px] text-muted-foreground"> +{fmt(p.resistance_dist_pct, 1)}%</span>
                    </td>
                    <td className="text-center pl-3">
                      <span className={cn(p.vol_state === '放量' ? 'text-amber-400' : 'text-muted-foreground')}>
                        {p.vol_state} {fmt(p.tf?.['1h']?.vol_ratio, 2)}x
                      </span>
                    </td>
                    <td className="pl-3 text-muted-foreground">{p.btc_state}</td>
                    <td className={cn('pl-3 font-medium', verdictCls(p.verdict))}>{p.verdict}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <div className="text-[11px] text-muted-foreground leading-relaxed mt-2">
            感知层在网关本地算完，不调用任何外部模型：三周期各自判定「上升 / 下降 / 震荡 / 瀑布」，合成结构一致性，
            找 4h 区间与 1h 近端支撑压力，统计量能倍数，用 48 根 1h 收益相关性判断和 BTC 是同步还是背离。
            结论只做准入过滤：瀑布或下跌趋势里 RSI 仍低 → 禁止接刀；震荡且贴近支撑、15m 已超卖 → 可候选；其余观察。悬停任意一行可看完整判读。
          </div>
        </SectionCard>

        {/* 扫描表 */}
        <SectionCard
          title="当前信号扫描"
          headerAction={<span className="text-[11px] text-muted-foreground flex items-center gap-1"><Activity className="w-3 h-3" /> 评分 ≥ {cfg?.min_score} 即可开仓</span>}
        >
          <div className="overflow-x-auto">
            <table className="w-full text-xs">
              <thead className="text-muted-foreground">
                <tr className="border-b border-quant-border">
                  <th className="text-left py-2">币种</th>
                  <th className="text-right">现价</th>
                  <th className="text-right">24根回撤</th>
                  <th className="text-right">RSI(14)</th>
                  <th className="text-right">量比</th>
                  <th className="text-center">结构</th>
                  <th className="text-right">评分</th>
                  <th className="text-left pl-4">触发原因</th>
                  <th className="text-left pl-4">状态</th>
                </tr>
              </thead>
              <tbody>
                {data?.scan.map((s) => (
                  <tr key={s.symbol} className="border-b border-quant-border/50">
                    <td className="py-2 font-medium">{s.symbol}</td>
                    <td className="text-right">{s.price ? s.price.toFixed(6) : '--'}</td>
                    <td className={cn('text-right', s.dd >= (cfg?.dd_pct ?? 4) ? 'text-red-400' : '')}>{s.dd.toFixed(1)}%</td>
                    <td className={cn('text-right', s.rsi <= (cfg?.rsi_max ?? 30) ? 'text-emerald-400' : '')}>{s.rsi.toFixed(0)}</td>
                    <td className={cn('text-right', s.vol_mult >= (cfg?.vol_mult ?? 2) ? 'text-emerald-400' : '')}>
                      {s.vol_mult.toFixed(2)}x
                    </td>
                    <td className={cn('text-center', s.uptrend ? 'text-emerald-400' : 'text-red-400')}>
                      {s.uptrend ? '多头' : '空头'}
                    </td>
                    <td className="text-right font-semibold">{s.score}</td>
                    <td className="pl-4 text-muted-foreground">{(s.reasons ?? []).join(' / ') || '—'}</td>
                    <td className="pl-4">
                      {s.eligible ? (
                        <span className="text-emerald-400">可开仓</span>
                      ) : (
                        <span className="text-muted-foreground">{s.skip}</span>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </SectionCard>

        <div className="text-[11px] text-muted-foreground leading-relaxed border border-quant-border rounded-lg p-3">
          规则说明（v2.1）：先过三道闸——ADX 低于上限，或 EMA{cfg?.ema_fast ?? 50} 在 EMA{cfg?.ema_slow ?? 200} 上方（强趋势里的回调照接）、
          本根反弹确认（不接飞刀）、评分≥2；然后用「收盘价 − k×ATR」向下挂三档限价 maker 单。成交后止损/止盈全按入场时的 ATR 换算：−2.5ATR 硬止损、+1.5ATR 卖一半、+2.0ATR 清仓，
          浮盈过 1ATR 启动 0.6ATR 移动止盈。同数据回测：v1 固定比例 358 笔 PF 1.02；v2 42 笔 PF 1.30，ATR 档位加宽后
          35 笔 PF 1.71、胜率 80%。只做现货、不做空、不加杠杆。
        </div>
      </div>
    </div>
  )
}

export default BotsDip
