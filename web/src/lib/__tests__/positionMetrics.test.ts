import { describe, it, expect } from 'vitest'
import {
  buildSnapshot,
  derivePositionMetrics,
  deriveTakeProfitPlan,
  fmtDuration,
  describeConsistency,
  fmtMoney,
  fmtPnl,
  fmtPrice,
  fmtQty,
  fmtPct,
  fmtGap,
  type PositionSnapshot,
} from '@/lib/positionMetrics'
import type { StrategyItem, StrategyRuntimeResponse } from '@/types'

/**
 * 回归样本取自策略详情弹层真实截图：
 * 保证金 $5.00 / 名义 $500.10 / 权益 $3.59 / 浮亏 -$0.912210 /
 * 收益率 -28.24% / 现价 71.16 / 均价 71.13 / 数量 7.034 / 做空 / 止盈 70.348。
 * 这些是上报值，不是 mock——本测试验证「按同一快照能算出什么、哪里对不上」。
 */
function sampleStrategy(overrides: Partial<StrategyItem> = {}): StrategyItem {
  return {
    id: 'pos-1',
    name: 'sample',
    status: 'running',
    margin: 5.0,
    notional: 500.1,
    current_equity: 3.59,
    realized_pnl: 0,
    unrealized_pnl: -0.91221,
    total_pnl_percent: -28.24,
    leverage: 20,
    market_type: 'swap',
    ...overrides,
  }
}

function sampleRuntime(): StrategyRuntimeResponse {
  return {
    status: {
      in_position: true,
      direction: 'short',
      avg_entry_price: 71.13,
      position_qty: 7.034,
    },
    price: 71.16,
    price_source: 'ws',
    config: {},
  }
}

const snapshot = (overrides: Partial<StrategyItem> = {}): PositionSnapshot =>
  buildSnapshot(sampleStrategy(overrides), sampleRuntime(), 1_700_000_000_000)

describe('buildSnapshot', () => {
  it('把 strategy 账本与 runtime 行情合成同一份快照', () => {
    const s = snapshot()
    expect(s.qty).toBe(7.034)
    expect(s.avgPrice).toBe(71.13)
    expect(s.markPrice).toBe(71.16)
    expect(s.side).toBe('short')
    expect(s.priceSource).toBe('ws')
    expect(s.isContract).toBe(true)
  })

  it('严格区分 null（未上报）与 0（有效账本值）', () => {
    expect(snapshot().realizedPnl).toBe(0)
    const noRealized = { ...sampleStrategy(), realized_pnl: undefined }
    expect(buildSnapshot(noRealized, sampleRuntime()).realizedPnl).toBeNull()
  })

  it('price=0 表示取不到价，不得当成有效行情', () => {
    const runtime = sampleRuntime()
    runtime.price = 0
    expect(buildSnapshot(sampleStrategy(), runtime).markPrice).toBeNull()
  })

  it('gateway 未上报风控字段时为 null，禁止伪造强平价/费用', () => {
    const s = snapshot()
    expect(s.liquidationPrice).toBeNull()
    expect(s.maintenanceMarginRate).toBeNull()
    expect(s.totalFees).toBeNull()
    expect(s.fundingFee).toBeNull()
    expect(s.riskDataSource).toBeNull()
  })

  it('gateway 上报费用/风控字段后按真实值透出，0 值仍是有效账本值', () => {
    const s = snapshot({
      total_fees: 0.70119,
      funding_fee: 0,
      maintenance_margin_rate: 0.004,
      liquidation_price: 70.35,
      risk_data_source: '按配置 mmr 推算，非账户实时值',
    })
    expect(s.totalFees).toBe(0.70119)
    expect(s.fundingFee).toBe(0)
    expect(s.maintenanceMarginRate).toBe(0.004)
    expect(s.liquidationPrice).toBe(70.35)
    expect(s.riskDataSource).toContain('配置 mmr')
  })
})

describe('derivePositionMetrics', () => {
  const m = derivePositionMetrics(snapshot())

  it('纯价格盈亏按做空方向计算', () => {
    expect(m.purePricePnl).toBeCloseTo(-0.21102, 5)
  })

  it('名义仓位按「数量 × 均价」口径（后端口径，不是数量 × 现价）', () => {
    expect(m.notionalFromQtyAvg).toBeCloseTo(500.32842, 5)
    expect(m.notionalFromQtyMark).toBeCloseTo(500.53944, 5)
  })

  it('浮亏是扣费后净额，隐含费用 = 浮亏 − 纯价格盈亏', () => {
    expect(m.consistency.impliedFees).toBeCloseTo(-0.70119, 5)
  })

  it('净盈亏与两种收益率分母都明确', () => {
    expect(m.netPnl).toBeCloseTo(-1.41, 5)
    expect(m.roiOnMargin).toBeCloseTo(-28.2, 5)
    expect(m.roiOnNotional).toBeCloseTo(-0.28194, 4)
    expect(m.marginRate).toBeCloseTo(0.9998, 4)
  })

  it('勾稽差额真实暴露数据不同步，而不是被静默吞掉', () => {
    expect(m.consistency.notionalGap).toBeCloseTo(-0.22842, 5)
    expect(m.consistency.equityGap).toBeCloseTo(-0.49779, 5)
    expect(m.consistency.roiGap).toBeCloseTo(-0.04, 5)
    expect(m.consistency.hasDrift).toBe(true)
  })

  it('已实现盈亏未上报时权益无法勾稽，说明文字如实提示', () => {
    const noRealized = { ...sampleStrategy(), realized_pnl: undefined }
    const c = derivePositionMetrics(buildSnapshot(noRealized, sampleRuntime())).consistency
    expect(c.equityGap).toBeNull()
    expect(describeConsistency(c)[0]).toContain('已实现盈亏未上报')
  })

  it('无持仓行情时纯价格盈亏为 null，不做零值兜底', () => {
    const c = derivePositionMetrics(buildSnapshot(sampleStrategy(), null)).consistency
    expect(c.impliedFees).toBeNull()
  })
})

describe('deriveTakeProfitPlan 止盈口径', () => {
  it('静态止盈：做空目标价在均价下方（均价 71.13 × (1 − 1.1%) = 70.35）', () => {
    const tp = deriveTakeProfitPlan({
      side: 'short',
      avgPrice: 71.13,
      markPrice: 71.16,
      inPosition: true,
      tpMode: 'static',
      takeProfitRatio: 0.011,
    })
    expect(tp.mode).toBe('static')
    expect(tp.target).toBeCloseTo(70.348, 3)
    expect(tp.drawback).toBeNull()
    expect(tp.basis).toBe('下方 1.1%')
    expect(tp.distancePct).toBeCloseTo(1.14, 2)
  })

  it('移动止盈：取最先触发的首档算目标价，回撤取该档 drawback', () => {
    const tp = deriveTakeProfitPlan({
      side: 'long',
      avgPrice: 100,
      markPrice: 101,
      inPosition: true,
      tpMode: 'moving',
      tiers: [
        { ratio: 0.03, drawback: 0.2 },
        { ratio: 0.01, drawback: 0.1 },
      ],
    })
    expect(tp.mode).toBe('moving')
    expect(tp.target).toBeCloseTo(101, 6)
    expect(tp.drawback).toBeCloseTo(0.1, 6)
    expect(tp.basisFull).toBe('均价上方 1.0%（移动首档）')
  })

  it('未持仓 / 无均价：不编目标价，返回 null 由展示层渲染「—」', () => {
    const flat = deriveTakeProfitPlan({
      side: 'short',
      avgPrice: null,
      markPrice: 71.16,
      inPosition: false,
      tpMode: 'static',
      takeProfitRatio: 0.011,
    })
    expect(flat.target).toBeNull()
    expect(flat.basis).toBeNull()
    expect(flat.mode).toBe('static')
  })

  it('配置没有止盈参数 → mode=none，不给默认比例', () => {
    expect(
      deriveTakeProfitPlan({ side: 'long', avgPrice: 100, markPrice: 100, inPosition: true }).mode
    ).toBe('none')
  })

  it('时长格式：秒/分/小时/天，非法值回「—」', () => {
    expect(fmtDuration(30_000)).toBe('30 秒')
    expect(fmtDuration(90_000)).toBe('1 分 30 秒')
    expect(fmtDuration(4_320_000)).toBe('1 小时 12 分')
    expect(fmtDuration(90_000_000)).toBe('1 天 1 小时')
    expect(fmtDuration(-1)).toBe('—')
  })
})

describe('统一格式化', () => {
  it('0 是有效值，显示 $0.00 而不是伪装成「-」', () => {
    expect(fmtPnl(0)).toBe('$0.00')
    expect(fmtPnl(null)).toBe('—')
    expect(fmtMoney(null)).toBe('—')
  })

  it('小额盈亏不再出现 6 位小数', () => {
    expect(fmtPnl(-0.91221)).toBe('-$0.91')
    expect(fmtPnl(0.0012)).toBe('+$0.0012')
  })

  it('金额/价格/数量/百分比精度统一', () => {
    expect(fmtMoney(500.1)).toBe('$500.10')
    expect(fmtPrice(70.348)).toBe('70.35')
    expect(fmtQty(7.034)).toBe('7.034')
    expect(fmtPct(-28.2, true)).toBe('-28.20%')
    expect(fmtGap(-0.49779)).toBe('-$0.50')
  })
})
