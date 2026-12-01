import { useMemo, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { PageHeader } from '@/components/ui/PageHeader'
import { SectionCard } from '@/components/ui/SectionCard'
import { Badge } from '@/components/ui/Badge'
import { Button } from '@/components/ui/Button'
import { Skeleton } from '@/components/ui/Skeleton'
import { semiDivergenceApi, type SemiBacktestRow, type SemiScanItem } from '@/lib/researchApi'
import { cn } from '@/lib/utils'
import { Radar, RefreshCw, ArrowUpRight, ArrowDownRight, Minus } from 'lucide-react'

const INTERVALS = ['15m', '1h', '4h'] as const

const HOURS_PER_BAR: Record<string, number> = { '15m': 0.25, '30m': 0.5, '1h': 1, '2h': 2, '4h': 4, '1d': 24 }

function ageText(bars: number, interval: string): string {
  const h = bars * (HOURS_PER_BAR[interval] ?? 1)
  if (h < 24) return `${h % 1 === 0 ? h : h.toFixed(1)} 小时`
  return `${(h / 24).toFixed(1)} 天`
}

function fmt(n?: number, d = 2): string {
  if (n === undefined || n === null || Number.isNaN(n)) return '-'
  return n.toFixed(d)
}

function fmtPct(n?: number, d = 3): string {
  if (n === undefined || n === null || Number.isNaN(n)) return '-'
  return `${n > 0 ? '+' : ''}${n.toFixed(d)}%`
}

const STATE_META: Record<SemiScanItem['state'], { text: string; variant: 'success' | 'error' | 'warning' | 'neutral' }> = {
  long_trigger: { text: '做多触发', variant: 'success' },
  short_trigger: { text: '做空触发', variant: 'error' },
  long_watch: { text: '等做多触发', variant: 'warning' },
  short_watch: { text: '等做空触发', variant: 'warning' },
  long_expired: { text: '无活跃信号', variant: 'neutral' },
  short_expired: { text: '无活跃信号', variant: 'neutral' },
  none: { text: '无背离形态', variant: 'neutral' },
}

function HistSparkline({ hist, times }: { hist: number[]; times: number[] }) {
  const max = useMemo(() => Math.max(...hist.map((v) => Math.abs(v)), 1e-9), [hist])
  if (!hist.length) return null
  return (
    <div className="flex h-14 items-end gap-[2px]">
      {hist.map((v, i) => (
        <div
          key={i}
          className={cn('flex-1 rounded-t-[1px]', v >= 0 ? 'bg-[#52c41a]/70' : 'bg-[#f5222d]/70')}
          style={{ height: `${Math.max(3, (Math.abs(v) / max) * 100)}%` }}
          title={`${times[i] ? new Date(times[i]).toLocaleString('zh-CN') : ''} · hist ${v.toFixed(4)}`}
        />
      ))}
    </div>
  )
}

function TrendPill({ trend, interval }: { trend: SemiScanItem['higher_trend']; interval: string }) {
  if (trend === 'unknown') {
    return <Badge variant="neutral">趋势数据缺失</Badge>
  }
  if (trend === 'flat') {
    return (
      <Badge variant="neutral">
        <Minus className="h-3 w-3" />
        {interval} 趋势走平
      </Badge>
    )
  }
  const up = trend === 'up'
  return (
    <Badge variant={up ? 'success' : 'error'}>
      {up ? <ArrowUpRight className="h-3 w-3" /> : <ArrowDownRight className="h-3 w-3" />}
      {interval} EMA50/200 {up ? '多头' : '空头'}
    </Badge>
  )
}

function SetupDetail({ item, interval }: { item: SemiScanItem; interval: string }) {
  const s = item.setup
  if (!s) {
    return (
      <p className="text-xs leading-relaxed text-[#777]">
        最近 120 根内没有满足「零轴同侧两峰递增 + 价格新低/新高 + 幅度差 ≥ 1.2 倍」的形态。
      </p>
    )
  }
  const dirLong = s.direction === 'long'
  const r1 = s.pivot1.hist
  const r2 = s.pivot2.hist
  const ratio = Math.min(Math.abs(r1), Math.abs(r2)) > 0
    ? Math.max(Math.abs(r1), Math.abs(r2)) / Math.min(Math.abs(r1), Math.abs(r2))
    : 0
  const needAbs = Math.abs(s.need_hist)
  const nowAbs = Math.abs(s.hist_now)
  const progress = needAbs > 0 ? Math.min(100, Math.max(0, (1 - nowAbs / needAbs) * 100)) : 0

  return (
    <div className="space-y-2 text-xs">
      <div className="flex items-center justify-between">
        <span className="text-[#888]">{dirLong ? '零轴下方波谷' : '零轴上方波峰'}</span>
        <span className="font-mono text-foreground">
          {fmt(r1, 4)} → {fmt(r2, 4)}
          <span className="ml-2 text-[#faad14]">幅度 {fmt(ratio, 2)}×</span>
        </span>
      </div>
      <div className="flex items-center justify-between">
        <span className="text-[#888]">{dirLong ? '对应价格低点' : '对应价格高点'}</span>
        <span className="font-mono text-foreground">
          {fmt(s.pivot1.price)} → {fmt(s.pivot2.price)}
          <span className={cn('ml-2', dirLong ? 'text-[#f5222d]' : 'text-[#52c41a]')}>
            {dirLong ? '新低' : '新高'}
          </span>
        </span>
      </div>
      <div className="flex items-center justify-between">
        <span className="text-[#888]">当前柱 / 触发阈值</span>
        <span className="font-mono text-foreground">
          {fmt(s.hist_now, 4)} / |{fmt(needAbs, 4)}|
        </span>
      </div>

      {s.triggered ? (
        <div className="mt-1 rounded-md border border-[#2a2a2a] bg-[#0d0d0d] p-2.5">
          {s.expired && (
            <p className="mb-1.5 text-[11px] text-[#888]">
              最近一次形态：{dirLong ? '做多' : '做空'} · {ageText(s.bars_since, interval)}前
            </p>
          )}
          <div className="mb-1 flex items-center justify-between">
            <span className="text-[#888]">关键 K</span>
            <span className="font-mono">{new Date(s.trigger_t).toLocaleString('zh-CN')}</span>
          </div>
          <div className="grid grid-cols-2 gap-y-1 font-mono">
            <span className="text-[#888]">参考入场</span>
            <span className="text-right">{fmt(s.entry)}</span>
            <span className="text-[#888]">止损</span>
            <span className="text-right">{fmt(s.stop)}</span>
            <span className="text-[#888]">1R 风险</span>
            <span className="text-right">{fmtPct(s.risk_pct, 2)}</span>
            <span className="text-[#888]">1R / 2R 目标</span>
            <span className="text-right">
              {fmt(dirLong ? s.entry + s.r : s.entry - s.r)} / {fmt(dirLong ? s.entry + 2 * s.r : s.entry - 2 * s.r)}
            </span>
          </div>
          <p className={cn('mt-1.5 text-[11px]', s.expired ? 'text-[#888]' : 'text-[#faad14]')}>{s.note}</p>
        </div>
      ) : (
        <div className="rounded-md border border-[#2a2a2a] bg-[#0d0d0d] p-2.5">
          <div className="mb-1 flex items-center justify-between text-[11px] text-[#888]">
            <span>柱收缩进度</span>
            <span>{fmt(progress, 0)}%</span>
          </div>
          <div className="h-1.5 w-full overflow-hidden rounded-full bg-[#222]">
            <div
              className={cn('h-full rounded-full', dirLong ? 'bg-[#52c41a]' : 'bg-[#f5222d]')}
              style={{ width: `${progress}%` }}
            />
          </div>
          <p className="mt-1.5 text-[11px] text-[#888]">{s.note}</p>
        </div>
      )}
    </div>
  )
}

function SymbolCard({ item, interval }: { item: SemiScanItem; interval: string }) {
  const meta = STATE_META[item.state] ?? STATE_META.none
  return (
    <div className="rounded-xl border border-[#1c1c1c] bg-[#111] p-4">
      <div className="mb-3 flex items-center justify-between">
        <div>
          <div className="text-sm font-semibold text-foreground">{item.symbol.replace('USDT', '')}</div>
          <div className="font-mono text-lg text-foreground">{fmt(item.price)}</div>
        </div>
        <Badge variant={meta.variant} dot>
          {meta.text}
        </Badge>
      </div>

      {item.error ? (
        <p className="text-xs text-[#f5222d]">{item.error}</p>
      ) : (
        <>
          <div className="mb-3 flex flex-wrap items-center gap-1.5">
            <Badge variant="neutral">ATR13 {fmt(item.atr13, 3)}</Badge>
            <TrendPill trend={item.higher_trend} interval={item.higher_interval} />
          </div>
          <HistSparkline hist={item.hist} times={item.times} />
          <div className="mt-3 border-t border-[#1c1c1c] pt-3">
            <SetupDetail item={item} interval={interval} />
          </div>
        </>
      )}
    </div>
  )
}

function pfClass(v: number): string {
  if (v >= 1.5) return 'text-[#52c41a] font-semibold'
  if (v >= 1.1) return 'text-[#95de64]'
  if (v >= 1.0) return 'text-[#faad14]'
  return 'text-[#f5222d]'
}

function BacktestTable({ rows, interval }: { rows: SemiBacktestRow[]; interval: string }) {
  const filtered = rows.filter((r) => r.interval === interval)
  if (!filtered.length) return null
  return (
    <div className="overflow-x-auto">
      <table className="w-full text-xs">
        <thead>
          <tr className="border-b border-[#1c1c1c] text-left text-[#888]">
            <th className="pb-2 pr-3 font-normal">标的</th>
            <th className="pb-2 pr-3 font-normal">过滤</th>
            <th className="pb-2 pr-3 font-normal">峰数</th>
            <th className="pb-2 pr-3 text-right font-normal">信号</th>
            <th className="pb-2 pr-3 text-right font-normal">胜率</th>
            <th className="pb-2 pr-3 text-right font-normal">PF(10bp)</th>
            <th className="pb-2 pr-3 text-right font-normal">PF(4bp)</th>
            <th className="pb-2 text-right font-normal">单笔均值</th>
          </tr>
        </thead>
        <tbody className="font-mono">
          {filtered.map((r, i) => (
            <tr key={i} className="border-b border-[#161616] last:border-0">
              <td className="py-1.5 pr-3">{r.symbol.replace('USDT', '')}</td>
              <td className="py-1.5 pr-3 font-sans text-[#999]">{r.filter === 'none' ? '无' : r.filter}</td>
              <td className="py-1.5 pr-3">{r.peaks}</td>
              <td className="py-1.5 pr-3 text-right">{r.signals}</td>
              <td className="py-1.5 pr-3 text-right">{fmt(r.win_rate, 1)}%</td>
              <td className={cn('py-1.5 pr-3 text-right', pfClass(r.pf10))}>{fmt(r.pf10, 2)}</td>
              <td className={cn('py-1.5 pr-3 text-right', pfClass(r.pf4))}>{fmt(r.pf4, 2)}</td>
              <td className={cn('py-1.5 text-right', r.mean10 > 0 ? 'text-[#52c41a]' : 'text-[#f5222d]')}>
                {fmtPct(r.mean10)}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}

export function SemiDivergencePage() {
  const [tf, setTf] = useState<string>('1h')
  const [btInterval, setBtInterval] = useState<string>('1h')

  const { data, isLoading, isFetching, refetch, dataUpdatedAt } = useQuery({
    queryKey: ['semi-divergence', tf],
    queryFn: () => semiDivergenceApi.scan({ interval: tf }),
    refetchInterval: 60000,
    staleTime: 30000,
  })

  return (
    <div className="space-y-4">
      <PageHeader
        icon={<Radar className="h-5 w-5" />}
        title="半神背离"
        subtitle="MACD 13/34/9 零轴背离 · 波谷抬高 + 价格新低 + 柱收缩触发 · ATR13 结构止损"
        actions={
          <div className="flex items-center gap-2">
            <div className="flex overflow-hidden rounded-md border border-[#2a2a2a]">
              {INTERVALS.map((it) => (
                <button
                  key={it}
                  onClick={() => setTf(it)}
                  className={cn(
                    'px-3 py-1.5 text-xs transition-colors',
                    tf === it ? 'bg-quant-gold/15 text-quant-gold' : 'text-[#888] hover:bg-white/5'
                  )}
                >
                  {it}
                </button>
              ))}
            </div>
            <Button variant="outline" size="sm" onClick={() => refetch()} disabled={isFetching}>
              <RefreshCw className={cn('mr-1 h-3.5 w-3.5', isFetching && 'animate-spin')} />
              刷新
            </Button>
          </div>
        }
      />

      <div className="flex flex-wrap items-center gap-2 text-[11px] text-[#777]">
        <span>60 秒自动刷新</span>
        <span>·</span>
        <span>数据：币安 U 本位永续</span>
        {dataUpdatedAt > 0 && (
          <>
            <span>·</span>
            <span>更新于 {new Date(dataUpdatedAt).toLocaleTimeString('zh-CN')}</span>
          </>
        )}
      </div>

      {isLoading ? (
        <div className="grid grid-cols-1 gap-3 md:grid-cols-3">
          {[0, 1, 2].map((i) => (
            <Skeleton key={i} className="h-72 w-full" />
          ))}
        </div>
      ) : (
        <div className="grid grid-cols-1 gap-3 md:grid-cols-3">
          {(data?.items ?? []).map((item) => (
            <SymbolCard key={item.symbol} item={item} interval={tf} />
          ))}
        </div>
      )}

      <SectionCard
        title="回测口径（真实成本三档）"
        headerAction={
          <div className="flex overflow-hidden rounded-md border border-[#2a2a2a]">
            {['15m', '1h'].map((it) => (
              <button
                key={it}
                onClick={() => setBtInterval(it)}
                className={cn(
                  'px-2.5 py-1 text-[11px] transition-colors',
                  btInterval === it ? 'bg-quant-gold/15 text-quant-gold' : 'text-[#888] hover:bg-white/5'
                )}
              >
                {it}
              </button>
            ))}
          </div>
        }
      >
        <BacktestTable rows={data?.backtest ?? []} interval={btInterval} />
        <p className="mt-3 text-[11px] leading-relaxed text-[#777]">
          {btInterval === '15m' ? '样本期 62.5 天（5000 根 15m）。' : '样本期 125 天（2500 根 1h）。'}
          成本 10bp = taker 双边，4bp = maker 双边 + 滑点。PF &lt; 1 即负期望。
        </p>
      </SectionCard>

      <div className="grid grid-cols-1 gap-3 lg:grid-cols-2">
        <SectionCard title="规则">
          <ol className="list-decimal space-y-1.5 pl-4 text-xs leading-relaxed text-[#aaa]">
            <li>MACD 快线 13 / 慢线 34 / 信号 9，只看柱，不看金叉死叉。</li>
            <li>做多：零轴下方相邻两个波谷抬高，且两谷幅度差 ≥ 1.2 倍。</li>
            <li>同时对应 K 线低点连续降低（价格新低、动能不新低）；做空镜像。</li>
            <li>第二波谷确认后 8 根内，柱第一次收缩的那根收盘 = 关键 K。</li>
            <li>下一根开盘入场，止损 = 关键 K 低点 − ATR(13)，1R 出一半、2R 出剩余。</li>
          </ol>
        </SectionCard>

        <SectionCard title="本轮结论">
          <ul className="space-y-2 text-xs leading-relaxed text-[#aaa]">
            <li>
              <span className="text-[#f5222d]">15m 不可用</span>：三个标的 PF 0.68~0.88，单笔期望 0.03~0.05%
              扛不住 0.04~0.10% 的双边成本。
            </li>
            <li>
              <span className="text-[#faad14]">周期越大越有效</span>：同一信号换到 1h，ETH 从 PF 0.88 升到 2.16，
              SOL 1.19，BTC 1.01。
            </li>
            <li>
              <span className="text-[#52c41a]">可用的只有 ETH 1h</span>：39 笔 / 125 天，PF 1.96~2.16，但样本薄，
              仍需更长历史做样本外确认。
            </li>
            <li>
              <span className="text-[#888]">宣传的 93% 胜率不成立</span>：实测 35%~54%，本质是低频反转信号，
              不是高频套利。
            </li>
          </ul>
        </SectionCard>
      </div>
    </div>
  )
}
