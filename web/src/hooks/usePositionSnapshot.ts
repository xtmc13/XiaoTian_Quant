import { useQuery } from '@tanstack/react-query'
import { strategyApi } from '@/lib/api'
import type { StrategyItem, StrategyRuntimeResponse } from '@/types'
import { buildSnapshot, type PositionSnapshot } from '@/lib/positionMetrics'

/** 与 RuntimePanel 原轮询周期一致，避免两处刷新节奏不同。 */
export const RUNTIME_POLL_MS = 5000

export interface PositionSnapshotResult {
  snapshot: PositionSnapshot | null
  runtime: StrategyRuntimeResponse | null
  isLoading: boolean
  isError: boolean
}

/**
 * 持仓详情唯一取数入口：一次 runtime 轮询 + strategy 账本 → 单一快照。
 *
 * 修复前：StrategyRuntimeSummary 读列表接口的账本，RuntimePanel 自己 5s 轮询
 * runtime 接口，两路数据不同步（名义仓位/浮亏/现价来自不同时刻）。
 * 现在资金汇总卡与运行面板共用这里返回的 snapshot / runtime，
 * 且 queryKey 与 RuntimePanel 保持一致，react-query 会共享缓存、不重复发请求。
 */
export function usePositionSnapshot(strategy: StrategyItem | null): PositionSnapshotResult {
  const enabled = !!strategy && strategy.status === 'running'
  const query = useQuery<StrategyRuntimeResponse>({
    queryKey: ['strategy-runtime', strategy?.id],
    queryFn: () => strategyApi.runtime(strategy!.id),
    refetchInterval: RUNTIME_POLL_MS,
    enabled,
  })

  // dataUpdatedAt 是这批数据的真实落库时刻，比 Date.now() 更适合标注快照新鲜度。
  const snapshot = strategy
    ? buildSnapshot(strategy, query.data ?? null, query.dataUpdatedAt || Date.now())
    : null

  return {
    snapshot,
    runtime: query.data ?? null,
    isLoading: enabled && query.isLoading,
    isError: enabled && query.isError,
  }
}
