package store

import (
	"strconv"
	"strings"
	"time"
)

// ── 模拟盘「账本重置基线」──
//
// 问题背景（2026-11-28 实证）：`POST /api/paper/account` 改余额/重置走
// paper.SetBalance，会把 paper 账户的持仓与 base 余额整表清空，但策略账本
// （xt_orders 里 client_oid "sig:<id>" 的成交）不会跟着清。于是同一时刻起
// 两边各自记账：账户从 0 起步，账本还带着清空前的净持仓与已实现盈亏，
// 出现「账本净额 7.042 SOL / paper 背书 0.025 SOL」这类幽灵仓位，且
// 名义仓位、权益、收益率全部按幽灵量算。
//
// 口径：重置时刻落盘为 pairlist_settings.paper_reset_at（Unix 毫秒）。
// 之后所有 paper 成交聚合（净持仓重建、逐笔分档重建、绩效计提）只统计
// updated_at 不早于该时刻的成交——等价于「paper 账户重启后从 0 重新记账」，
// 与账户语义严格一致。live 成交（exchange<>paper）不受影响。

const paperResetAtKey = "paper_reset_at"

// PaperResetAtMs 返回模拟盘账本基线（Unix 毫秒，同 xt_orders.updated_at 口径）。
// 0 表示从未重置过，按全量账本统计。每次直读 DB（一条 pairlist_settings 点查，
// 与账本聚合同请求内的额外开销可忽略），避免进程级缓存和测试库串味。
func PaperResetAtMs() int64 {
	if db == nil {
		return 0
	}
	var s string
	if err := db.QueryRow(`SELECT value FROM pairlist_settings WHERE key=$1`, paperResetAtKey).Scan(&s); err != nil {
		return 0
	}
	ms, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || ms <= 0 {
		return 0
	}
	return ms
}

// SavePaperResetAt 落盘模拟盘账本重置基线（重置账户时调用）。
func SavePaperResetAt(ms int64) error {
	if db == nil {
		return nil
	}
	if ms <= 0 {
		ms = time.Now().UnixMilli()
	}
	_, err := db.Exec(`INSERT INTO pairlist_settings (key, value, updated_at) VALUES ($1,$2,$3)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at`,
		paperResetAtKey, strconv.FormatInt(ms, 10), time.Now().UnixMilli())
	return err
}
