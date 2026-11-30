import { useEffect, useMemo, useRef, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { cn } from '@/lib/utils'
import { Button } from '@/components/ui/Button'
import { ArrowLeft, Sparkles } from 'lucide-react'
import { strategyApi } from '@/lib/api'
import {
  useStrategyCreateForm,
  StrategyCreateFormSections,
  CREATE_SECTION_IDS,
} from '@/components/strategy/StrategyCreateForm'
import { StrategyVersionHistory } from '@/components/strategy/StrategyVersionHistory'
import { apiPayloadToCraParams } from '@/components/strategy/CRAParamForm'
import { INDICATOR_STRAT_SHORTCUTS } from '@/components/strategy/StrategyFormFields'

const STEPS = [
  { id: 'create-sec-presets', label: '快速预设' },
  { id: 'create-sec-basic', label: '基础信息' },
  { id: 'create-sec-params', label: '参数 · 指标与壳' },
  { id: 'create-sec-exec', label: '消息通知' },
] as const

/**
 * 创建/编辑策略独立页（/create）：
 * - market=spot → 现货专用表单（SpotStrategyForm：区间/格数/每格金额/循环/费率）；
 *   market=contract → 合约表单（StrategyCreateForm，CRAParamForm + IndicatorPicker）。
 * - ?id= 编辑模式：拉取配置回填（现货自定义键优先、CRA 映射键回退），保存走 update。
 * 顶栏 = 返回 + 标题 + 现货/合约大切换 + 保存；左侧 sticky 步骤导航。
 */
export function CreateStrategyPage() {
  const navigate = useNavigate()
  const [searchParams, setSearchParams] = useSearchParams()
  const urlMarket: 'spot' | 'contract' = searchParams.get('market') === 'spot' ? 'spot' : 'contract'
  const editId = searchParams.get('id') || undefined

  const { data: editingItem } = useQuery({
    queryKey: ['strategy', editId],
    queryFn: () => strategyApi.get(editId as string),
    enabled: !!editId,
  })

  // 编辑时以记录自身市场为准（覆盖 URL）。
  const market: 'spot' | 'contract' =
    editId && editingItem ? (editingItem.market_type === 'spot' ? 'spot' : 'contract') : urlMarket

  const populatedFor = useRef<string | null>(null)

  // 编辑回填：config_json 解析结果传给 hook（现货网格自定义键优先还原）。
  // useMemo 避免每次渲染重复 JSON.parse（hook 侧回填以网格键内容签名为
  // 依赖，对引用不稳定已健壮——M8）。
  const editConfig = useMemo(() => {
    if (!editId || !editingItem) return undefined
    try {
      return JSON.parse(editingItem.config_json || '{}') as Record<string, unknown>
    } catch {
      return undefined
    }
  }, [editId, editingItem])

  // 快捷入口支持 ?type=xxx（如 /create?market=spot&type=support_rebound）：
  // 新创建场景直接以该类型初始化（策略参数定义由后端 param-defs 驱动渲染）。
  const urlType = searchParams.get('type') || undefined
  // 指标策略快捷卡（机器人中心/策略管理侧栏）附加 ?indicator=xx：创建场景预选
  // 开仓指标选择器（CRA 壳 + 指标 = 币富"指标策略"）；编辑回填优先于预选。
  const urlIndicator = searchParams.get('indicator') || undefined
  // 策略身份说明条：仅快捷卡进入的创建场景显示（编辑模式身份由已有配置承担）；
  // 非法 indicator 与 hook 侧预选同样忽略。
  const indicatorShortcut =
    !editId && urlIndicator ? INDICATOR_STRAT_SHORTCUTS.find((s) => s.indicator === urlIndicator) : undefined

  const form = useStrategyCreateForm(
    market,
    () => navigate('/bots'),
    // editId 来自 URL，首渲染即传入：hook 从第一帧就处于编辑模式（关闭服务端
    // 默认参数叠加、不做快捷指标预选），避免首渲染先按“创建模式”跑一遍默认
    // 初始化、异步回填到达后再被创建态 effect 覆盖。initialType/initialConfig
    // 在详情加载后补齐。
    editId
      ? {
          editId,
          // 列表/详情接口归一化后策略类型在 type/strategy_name 字段
          // （strategy_type 恒为空——曾导致编辑页回退 cra_spot 显示错表单）。
          initialType: editingItem?.strategy_type ?? editingItem?.type,
          initialConfig: editConfig,
        }
      : urlType || urlIndicator
        ? { initialType: urlType, initialIndicator: urlIndicator }
        : undefined
  )

  // 编辑回填（现货/合约同一套原创建表单）：config_json → CRAParams（指标
  // detectOpenIndicator 双键回退在 apiPayloadToCraParams 内）。现货记录含
  // CRA 映射键即可完整回填；纯现货自定义键（price_lower 等）记录回退默认。
  useEffect(() => {
    if (!editId || !editingItem) return
    if (populatedFor.current === editId) return
    populatedFor.current = editId
    let cfg: Record<string, unknown> = {}
    try {
      cfg = JSON.parse(editingItem.config_json || '{}') as Record<string, unknown>
    } catch {
      cfg = {}
    }
    form.setName(editingItem.name || '')
    if (editingItem.symbol) form.setSymbol(editingItem.symbol)
    if (editingItem.timeframe) form.setTimeframe(editingItem.timeframe)
    if (Array.isArray(cfg.selected_exchanges)) form.setSelectedExchanges(cfg.selected_exchanges as string[])
    // L12：保证金模式回填真实值（config_json 优先，顶层列兜底；缺省全仓）。
    const mm = (cfg.margin_mode ?? (editingItem as { margin_mode?: string }).margin_mode) as string | undefined
    if (mm === 'isolated' || mm === 'cross') form.setMarginMode(mm)
    // 执行模式回填：与 StrategyCreateModal 同口径，仅 live 保留实盘，其余归模拟盘。
    // 漏填会让表单默认 paper，编辑保存时把已上线的实盘策略压回模拟盘。
    const em = ((editingItem.execution_mode ??
      (editingItem as { mode?: string }).mode) as string | undefined)?.toLowerCase()
    form.setExecutionMode(em === 'live' ? 'live' : 'paper')
    form.setCraParams(apiPayloadToCraParams(cfg))
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [editId, editingItem])

  const steps = STEPS
  const [activeStep, setActiveStep] = useState<string>(steps[0].id)
  const mainRef = useRef<HTMLDivElement>(null)

  useEffect(() => {
    const root = mainRef.current
    if (!root) return
    const sections = CREATE_SECTION_IDS.map((id) => document.getElementById(id)).filter(
      (el): el is HTMLElement => el != null
    )
    if (sections.length === 0) return
    const observer = new IntersectionObserver(
      (entries) => {
        for (const entry of entries) {
          if (entry.isIntersecting) {
            setActiveStep(entry.target.id)
            break
          }
        }
      },
      { rootMargin: '-15% 0px -70% 0px', threshold: 0 }
    )
    sections.forEach((s) => observer.observe(s))
    return () => observer.disconnect()
  }, [market])

  const jumpTo = (id: string) => {
    setActiveStep(id)
    document.getElementById(id)?.scrollIntoView({ behavior: 'smooth', block: 'start' })
  }

  const goBack = () => {
    if (window.history.length > 1) navigate(-1)
    else navigate('/bots')
  }

  const handleSave = () => {
    void form.handleSubmit()
  }

  const saveLabel = form.isSubmitting ? '保存中...' : editId ? '保存修改' : '保存策略'

  return (
    <div ref={mainRef} className="h-full overflow-y-auto p-4 sm:p-5">
      <div className="mx-auto max-w-6xl space-y-4">
        {/* 顶栏 */}
        <div className="flex items-center gap-3 flex-wrap">
          <button
            onClick={goBack}
            className="px-3 py-1.5 rounded-lg bg-quant-card border border-quant-border text-xs text-muted-foreground hover:text-foreground transition-colors flex items-center gap-1.5"
          >
            <ArrowLeft className="w-3.5 h-3.5" /> 返回
          </button>
          {/* 标题即市场（纯文字，无切换开关）：市场由入口决定——机器人中心
              点「现货策略机器人/合约策略机器人」进入；编辑时以记录自身市场为准。 */}
          <span className="font-bold text-sm">
            {editId ? '编辑' : '创建'}
            {market === 'spot' ? '现货策略' : '合约策略'}
          </span>
          <span className="flex-1" />
          <Button variant="primary" size="sm" isLoading={form.isSubmitting} onClick={handleSave}>
            {saveLabel}
          </Button>
        </div>

        <div className="flex gap-4 items-start">
          {/* 左侧步骤导航（sticky） */}
          <div className="w-44 shrink-0 bg-quant-card border border-quant-border rounded-xl p-3 sticky top-4 hidden sm:block">
            {steps.map((s, i) => {
              const active = activeStep === s.id
              return (
                <button
                  key={s.id}
                  onClick={() => jumpTo(s.id)}
                  className={cn(
                    'w-full flex items-center gap-2 py-2 rounded-lg px-1.5 text-left transition-colors',
                    active ? 'text-quant-gold' : 'text-muted-foreground hover:text-foreground'
                  )}
                >
                  <span
                    className={cn(
                      'w-5 h-5 rounded-full text-[10px] flex items-center justify-center font-bold shrink-0',
                      active ? 'bg-quant-gold text-black' : 'bg-quant-bg border border-quant-border'
                    )}
                  >
                    {i + 1}
                  </span>
                  <span className={cn('text-xs', active && 'font-bold')}>{s.label}</span>
                </button>
              )
            })}
            <div className="mt-3 pt-3 border-t border-quant-border text-[10px] text-muted-foreground leading-relaxed">
              点击步骤可跳转
              <br />
              已填内容自动保存
            </div>
          </div>

          {/* 右侧表单区：现货/合约统一用原创建表单（CRA 全套参数，合约多杠杆/逐全仓） */}
          <div className="flex-1 space-y-4 min-w-0">
            {/* 策略身份说明条：快捷卡（?indicator=）进入时把"壳 + 指标"组合语义摆到明面 */}
            {indicatorShortcut && (
              <div
                data-testid="strategy-identity-banner"
                className="rounded-xl border border-quant-gold/30 bg-quant-gold/5 px-4 py-3 flex items-start gap-2.5"
              >
                <Sparkles className="w-4 h-4 text-quant-gold shrink-0 mt-0.5" />
                <div className="text-xs leading-relaxed">
                  <span className="font-semibold text-quant-gold">{indicatorShortcut.label}</span>
                  <span className="text-muted-foreground"> = 智能补仓/移动止盈壳 + </span>
                  <span className="font-medium text-foreground">
                    {indicatorShortcut.label.replace(/\s?策略$/, '')} 开仓监测
                  </span>
                  <div className="text-[10px] text-muted-foreground mt-0.5">
                    首单/补仓阶梯/移动止盈/止损由壳统一管理，开仓时机由所选指标监测触发
                  </div>
                </div>
              </div>
            )}
            <StrategyCreateFormSections form={form} />
            {/* 历史版本（仅编辑模式）：更新前自动快照，支持手动快照/查看 JSON/恢复 */}
            {editId && <StrategyVersionHistory strategyId={editId} />}
            <div className="flex items-center justify-end gap-2 pb-4">
              <span className="text-[11px] text-muted-foreground mr-auto">
                预估总投入: <span className="text-foreground font-mono">${form.totalAddPosition.toFixed(2)}</span>
              </span>
              <Button variant="primary" size="sm" isLoading={form.isSubmitting} onClick={handleSave}>
                {saveLabel}
              </Button>
            </div>
          </div>
        </div>
      </div>
    </div>
  )
}

export default CreateStrategyPage
