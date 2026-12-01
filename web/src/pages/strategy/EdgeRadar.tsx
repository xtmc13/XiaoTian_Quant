import { useQuery } from '@tanstack/react-query'
import { PageHeader } from '@/components/ui/PageHeader'
import { SectionCard } from '@/components/ui/SectionCard'
import { Badge } from '@/components/ui/Badge'
import { Button } from '@/components/ui/Button'
import { Skeleton } from '@/components/ui/Skeleton'
import { edgeRadarApi, liquidationApi, type EdgeItem, type EdgeMarket, type LiqSymbol } from '@/lib/researchApi'
import { cn } from '@/lib/utils'
import { Radar, RefreshCw, ArrowUpRight, ArrowDownRight, Minus } from 'lucide-react'

function fmt(n?: number, d = 2): string {
  if (n === undefined || n === null || Number.isNaN(n)) return '-'
  return n.toFixed(d)
}

function Stars({ n }: { n: number }) {
  return (
    <span className="font-mono text-[11px] tracking-tight text-[#faad14]">
      {'★'.repeat(n)}
      <span className="text-[#333]">{'★'.repeat(Math.max(0, 5 - n))}</span>
    </span>
  )
}

function Dots({ n }: { n: number }) {
  return (
    <span className="font-mono text-[11px] tracking-tight text-[#1890ff]">
      {'●'.repeat(n)}
      <span className="text-[#333]">{'●'.repeat(Math.max(0, 5 - n))}</span>
    </span>
  )
}

const VERDICT_VARIANT: Record<string, 'success' | 'warning' | 'error' | 'neutral' | 'info'> = {
  推荐: 'success',
  值得试点: 'info',
  '可选（震荡市）': 'warning',
  '不建议单独做': 'error',
  本金不够: 'neutral',
  不适用: 'neutral',
}

function MarketCard({ m }: { m: EdgeMarket }) {
  if (m.error) {
    return (
      <div className="rounded-xl border border-[#1c1c1c] bg-[#111] p-4">
        <div className="text-sm font-semibold">{m.symbol.replace('USDT', '')}</div>
        <p className="mt-2 text-xs text-[#f5222d]">{m.error}</p>
      </div>
    )
  }
  const trendUp = m.trend === 'up'
  const trendDown = m.trend === 'down'
  return (
    <div className="rounded-xl border border-[#1c1c1c] bg-[#111] p-4">
      <div className="mb-2 flex items-baseline justify-between">
        <span className="text-sm font-semibold text-foreground">{m.symbol.replace('USDT', '')}</span>
        <span className={cn('font-mono text-xs', m.change_24h_pct >= 0 ? 'text-[#52c41a]' : 'text-[#f5222d]')}>
          {m.change_24h_pct >= 0 ? '+' : ''}
          {fmt(m.change_24h_pct, 2)}% / 24h
        </span>
      </div>
      <div className="mb-3 font-mono text-lg text-foreground">{fmt(m.price)}</div>
      <div className="grid grid-cols-2 gap-y-1.5 text-[11px]">
        <span className="text-[#888]">资金费率年化</span>
        <span className={cn('text-right font-mono', m.funding_annual >= 0 ? 'text-[#52c41a]' : 'text-[#f5222d]')}>
          {fmt(m.funding_annual, 1)}%
        </span>
        <span className="text-[#888]">4h 趋势</span>
        <span className="flex items-center justify-end gap-1">
          {trendUp && <ArrowUpRight className="h-3 w-3 text-[#52c41a]" />}
          {trendDown && <ArrowDownRight className="h-3 w-3 text-[#f5222d]" />}
          {!trendUp && !trendDown && <Minus className="h-3 w-3 text-[#888]" />}
          <span className={cn(trendUp ? 'text-[#52c41a]' : trendDown ? 'text-[#f5222d]' : 'text-[#888]')}>
            {trendUp ? '多头' : trendDown ? '空头' : '震荡'}
          </span>
        </span>
        <span className="text-[#888]">EMA200 偏离</span>
        <span className="text-right font-mono">{fmt(m.ema_dev_pct, 1)}%</span>
        <span className="text-[#888]">ATR14 / 价格</span>
        <span className="text-right font-mono">{fmt(m.atr_pct, 2)}%</span>
        <span className="text-[#888]">波动分位</span>
        <span className="text-right font-mono">{fmt(m.atr_percentile, 0)}%</span>
        <span className="text-[#888]">RSI14</span>
        <span className="text-right font-mono">{fmt(m.rsi14, 0)}</span>
      </div>
    </div>
  )
}

function scoreColor(v: number): string {
  if (v >= 70) return 'bg-[#52c41a]'
  if (v >= 40) return 'bg-[#faad14]'
  return 'bg-[#444]'
}

function EdgeCard({ e, rank }: { e: EdgeItem; rank: number }) {
  const variant = VERDICT_VARIANT[e.verdict] ?? 'neutral'
  return (
    <div className="rounded-xl border border-[#1c1c1c] bg-[#111] p-4">
      <div className="flex items-start justify-between gap-3">
        <div className="flex items-start gap-3">
          <div className="mt-0.5 w-5 shrink-0 text-center font-mono text-sm text-[#555]">{rank}</div>
          <div>
            <div className="flex flex-wrap items-center gap-2">
              <span className="text-sm font-semibold text-foreground">{e.name}</span>
              <Badge variant={variant}>{e.verdict}</Badge>
            </div>
            <p className="mt-1 text-xs leading-relaxed text-[#999]">{e.thesis}</p>
          </div>
        </div>
        <div className="shrink-0 text-right">
          <div className="font-mono text-lg text-foreground">{e.score}</div>
          <div className="text-[10px] text-[#666]">当前适配</div>
        </div>
      </div>

      <div className="mt-3 h-1.5 w-full overflow-hidden rounded-full bg-[#1e1e1e]">
        <div className={cn('h-full rounded-full', scoreColor(e.score))} style={{ width: `${Math.max(2, e.score)}%` }} />
      </div>
      <p className="mt-1 text-[11px] text-[#777]">{e.score_note}</p>

      <div className="mt-3 grid grid-cols-2 gap-2 border-t border-[#1c1c1c] pt-3 text-[11px] sm:grid-cols-4">
        <div>
          <div className="text-[#666]">证据强度</div>
          <Stars n={e.evidence} />
        </div>
        <div>
          <div className="text-[#666]">落地难度</div>
          <Dots n={e.effort} />
        </div>
        <div className="col-span-2">
          <div className="text-[#666]">本金门槛</div>
          <div className="text-[#aaa]">{e.capital_floor}</div>
        </div>
      </div>

      <div className="mt-2 space-y-1 text-[11px] leading-relaxed">
        <p className="text-[#888]">
          <span className="text-[#666]">证据 · </span>
          {e.evidence_note}
          <span className="ml-1 text-[#555]">[{e.source}]</span>
        </p>
        <p className="text-[#888]">
          <span className="text-[#666]">落点 · </span>
          {e.landing}
        </p>
      </div>
    </div>
  )
}

function usd(n: number): string {
  if (!n) return '0'
  if (n >= 1e6) return `${(n / 1e6).toFixed(2)}M`
  if (n >= 1e3) return `${(n / 1e3).toFixed(1)}K`
  return n.toFixed(0)
}

const LIQ_STATE: Record<string, { text: string; variant: 'success' | 'warning' | 'error' | 'neutral' }> = {
  normal: { text: '常态', variant: 'neutral' },
  elevated: { text: '放量', variant: 'warning' },
  cascade: { text: '瀑布', variant: 'error' },
}

function LiqRow({ item }: { item: LiqSymbol }) {
  const meta = LIQ_STATE[item.state] ?? LIQ_STATE.normal
  const buckets = item.buckets.slice(-30)
  const max = Math.max(...buckets.map((b) => b.buy + b.sell), 1)
  return (
    <div className="rounded-lg border border-[#1c1c1c] bg-[#0d0d0d] p-3">
      <div className="mb-2 flex items-center justify-between">
        <div className="flex items-center gap-2">
          <span className="text-xs font-semibold">{item.symbol.replace('USDT', '')}</span>
          <Badge variant={meta.variant}>{meta.text}</Badge>
        </div>
        <span className="font-mono text-xs text-[#999]">×{item.ratio.toFixed(1)} 基准</span>
      </div>
      <div className="mb-2 grid grid-cols-3 gap-1 text-[11px]">
        <div>
          <div className="text-[#666]">5m 强平</div>
          <div className="font-mono text-foreground">{usd(item.five_min)}</div>
        </div>
        <div>
          <div className="text-[#666]">60m</div>
          <div className="font-mono text-foreground">{usd(item.hour)}</div>
        </div>
        <div>
          <div className="text-[#666]">主导方向</div>
          <div className={cn('font-mono', item.dominant === 'buy' ? 'text-[#52c41a]' : 'text-[#f5222d]')}>
            {item.dominant === 'buy' ? '空头被平' : '多头被平'}
          </div>
        </div>
      </div>
      <div className="flex h-10 items-end gap-[2px]">
        {buckets.map((b, i) => {
          const total = b.buy + b.sell
          return (
            <div
              key={i}
              className="flex-1 rounded-t-[1px] bg-[#faad14]/60"
              style={{ height: `${Math.max(2, (total / max) * 100)}%` }}
              title={`${new Date(b.minute * 1000).toLocaleTimeString('zh-CN')} · 买平 ${usd(b.buy)} / 卖平 ${usd(b.sell)}`}
            />
          )
        })}
      </div>
    </div>
  )
}

function LiqPanel() {
  const { data, isLoading } = useQuery({
    queryKey: ['liq-tape'],
    queryFn: () => liquidationApi.get(),
    refetchInterval: 30000,
    staleTime: 15000,
  })
  if (isLoading) return <Skeleton className="h-40 w-full" />
  if (!data?.enabled) {
    return <p className="text-xs text-[#888]">{data?.message ?? '强平采集器未启动'}</p>
  }
  return (
    <div className="space-y-3">
      <div className="flex flex-wrap items-center gap-2 text-[11px] text-[#777]">
        <Badge variant={data.connected ? 'success' : 'warning'} dot>
          {data.connected ? '强平流已连接' : '重连中'}
        </Badge>
        {(data.sources ?? []).map((src) => (
          <span key={src.name} className="font-mono">
            {src.name} {src.connected ? '连' : '断'} · 帧{src.msgs} · 命中{src.events}
          </span>
        ))}
        <span>累计 {data.events.toLocaleString()} 笔</span>
      </div>
      <p className="text-[10px] leading-relaxed text-[#555]">
        本机到币安 fstream 的 WS 握手成功但零数据帧（区域限制，aggTrade/markPrice 同样为空），
        所以实际由 OKX 永续强平流供数；币安源保留，网络放开即自动生效。
      </p>
      <div className="grid grid-cols-1 gap-2 md:grid-cols-3">
        {data.items.map((it) => (
          <LiqRow key={it.symbol} item={it} />
        ))}
      </div>
      <p className="text-[11px] leading-relaxed text-[#666]">
        数据自部署起逐笔累计（币安已下线可回溯的强平历史接口）。倍数 ≥ 5 记「瀑布」，
        2~5 记「放量」；方向为 5m 内主导的强平侧，空头被平 → 反向做多候选。
      </p>
    </div>
  )
}

export function EdgeRadarPage() {
  const { data, isLoading, isFetching, refetch, dataUpdatedAt } = useQuery({
    queryKey: ['edge-radar'],
    queryFn: () => edgeRadarApi.get(),
    refetchInterval: 120000,
    staleTime: 60000,
  })

  const markets = data?.market ?? []
  const edges = data?.edges ?? []
  const avgFunding =
    markets.filter((m) => !m.error).reduce((a, m) => a + m.funding_annual, 0) / Math.max(1, markets.filter((m) => !m.error).length)

  return (
    <div className="space-y-4">
      <PageHeader
        icon={<Radar className="h-5 w-5" />}
        title="Edge 图谱"
        subtitle="按「证据强度 × 落地难度」排序，叠当前行情适配度 · 只判断该不该做，不产生交易信号"
        actions={
          <Button variant="outline" size="sm" onClick={() => refetch()} disabled={isFetching}>
            <RefreshCw className={cn('mr-1 h-3.5 w-3.5', isFetching && 'animate-spin')} />
            刷新
          </Button>
        }
      />

      <div className="flex flex-wrap items-center gap-2 text-[11px] text-[#777]">
        <span>2 分钟自动刷新</span>
        <span>·</span>
        <span>行情与资金费率：币安 U 本位永续 4h</span>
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
            <Skeleton key={i} className="h-40 w-full" />
          ))}
        </div>
      ) : (
        <div className="grid grid-cols-1 gap-3 md:grid-cols-3">
          {markets.map((m) => (
            <MarketCard key={m.symbol} m={m} />
          ))}
        </div>
      )}

      <SectionCard title={`策略排序（${edges.length} 类）`}>
        <div className="space-y-3">
          {isLoading
            ? [0, 1, 2].map((i) => <Skeleton key={i} className="h-40 w-full" />)
            : edges.map((e, i) => <EdgeCard key={e.key} e={e} rank={i + 1} />)}
        </div>
        {data?.note && <p className="mt-3 text-[11px] text-[#666]">{data.note}</p>}
      </SectionCard>

      <SectionCard title="清算瀑布 · 实时强平流">
        <LiqPanel />
      </SectionCard>

      <SectionCard title="给你的结论">
        <ul className="space-y-2 text-xs leading-relaxed text-[#aaa]">
          <li>
            <span className="text-[#52c41a]">能做的只有两件</span>：① 把现有 1h 趋势策略当主力（证据 4 星、难度 2 格、你已经跑通）；
            ② 清算瀑布反向接针试点（证据 3 星，但只需 Rust 行情层加一条强平流订阅）。
          </li>
          <li>
            <span className="text-[#faad14]">资金费率 carry 是证据最强（5 星）但你做不了</span>：需要现货+合约双腿，
            当前平均年化 {fmt(avgFunding, 1)}%，1.3U 本金按名义算一年不到 1U，还得先有现货腿和对账。
          </li>
          <li>
            <span className="text-[#f5222d]">均值回归和 9 档补仓是同一种风险</span>：高胜率、负期望、尾部很重。
            现有补仓倍数合计 91 倍首单名义，这才是账户最大的风险敞口，不是选哪个指标。
          </li>
          <li>
            <span className="text-[#888]">网格只在震荡市成立</span>：单格毛利要 0.4%~0.8% 才能盖住双边成本，
            你现在的 0.3% 止盈参数在网格上是负期望。
          </li>
        </ul>
      </SectionCard>
    </div>
  )
}
