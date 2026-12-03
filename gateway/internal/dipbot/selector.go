package dipbot

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// ── 自动选币 ──────────────────────────────────────────────
// 项目的选币器（gateway/internal/pairlist）已经能按 24h 涨跌幅 / 成交量 /
// 市值 / 各类过滤器产出白名单。这里不再实现第二套，直接把它的名单接进来：
//   handler 启动时注入 PairSource = PairlistManager.Whitelist("binance","USDT")
//   dip 每次扫描前调 EffectiveSymbols 拿一个最多 topN 的名单。
// 选币失败 / 名单为空时回退手写 Symbols，保证机器人不会因为选币器挂掉停摆。

// PairSource 由 handler 注入（返回已排序的白名单）。
var PairSource func() ([]string, error)

// PairRefresh 由 handler 注入（强制重建白名单，跳过选币器自身 TTL）。
var PairRefresh func() ([]string, error)

var (
	selMu   sync.Mutex
	selAt   time.Time
	selTop  int
	selList []string
	selNote string
)

const selTTL = 3 * time.Minute

// EffectiveSymbols 返回本轮要扫的币，以及来源标记（auto / static / auto-fallback）。
func EffectiveSymbols(cfg Config) ([]string, string) {
	if !cfg.AutoSymbols || PairSource == nil {
		return cfg.Symbols, "static"
	}
	top := cfg.AutoSymbolsTop
	if top <= 0 {
		top = 8
	}
	selMu.Lock()
	if len(selList) > 0 && selTop == top && time.Since(selAt) < selTTL {
		out := append([]string(nil), selList...)
		selMu.Unlock()
		return out, "auto"
	}
	selMu.Unlock()

	raw, err := PairSource()
	if err != nil || len(raw) == 0 {
		note := "选币器不可用"
		if err != nil {
			note = "选币器不可用: " + err.Error()
		}
		selMu.Lock()
		selNote = note
		selMu.Unlock()
		return cfg.Symbols, "auto-fallback"
	}
	excluded := map[string]bool{}
	for _, x := range cfg.AutoExclude {
		x = strings.ToUpper(strings.TrimSpace(strings.TrimSuffix(strings.ToUpper(strings.TrimSpace(x)), "USDT")))
		if x != "" {
			excluded[x] = true
		}
	}
	// 全市场模式：绕过选币器白名单，用一次 24h 快照把全部 USDT 现货过一遍，
	// 按涨跌幅排好序再交给本地 K 线复核（只对前 60 个拉 K 线，控制权重）。
	if cfg.AutoFullMarket {
		if all, err := market().GetAllTickers(); err == nil && len(all) > 0 {
			type tk struct {
				sym string
				ret float64
				qv  float64
			}
			list := make([]tk, 0, len(all))
			for _, t := range all {
				sym, _ := t["symbol"].(string)
				if !strings.HasSuffix(sym, "USDT") {
					continue
				}
				qv := toF(t["quoteVolume"])
				if cfg.AutoMinQuoteVol > 0 && qv < cfg.AutoMinQuoteVol {
					continue
				}
				list = append(list, tk{sym: sym, ret: toF(t["priceChangePercent"]), qv: qv})
			}
			sort.SliceStable(list, func(i, j int) bool {
				switch cfg.AutoRank {
				case "none":
					return list[i].qv > list[j].qv
				case "losers":
					return list[i].ret < list[j].ret
				default:
					return list[i].ret > list[j].ret
				}
			})
			raw = raw[:0]
			for _, x := range list {
				raw = append(raw, x.sym)
			}
		}
	}
	seen := map[string]bool{}
	cands := make([]string, 0, len(raw))
	for _, s := range raw {
		s = strings.ToUpper(strings.TrimSpace(s))
		if s == "" || !strings.HasSuffix(s, "USDT") || seen[s] {
			continue
		}
		if excluded[strings.TrimSuffix(s, "USDT")] {
			continue
		}
		seen[s] = true
		cands = append(cands, s)
	}

	// 本地复核 + 本地重排：
	// 选币器只给候选池（比如成交量前 50），真正排序在这里做——先剔薄盘/新股，
	// 再按 24h 涨跌幅重排取前 N。避开「涨幅榜前列全是没人交易的妖币」。
	type cand struct {
		sym string
		ret float64
	}
	pool := make([]cand, 0, len(cands))
	limit := len(cands)
	if limit > 60 {
		limit = 60
	}
	for _, s := range cands[:limit] {
		kl, err := market().FetchKlines(s, "1h", 240)
		if err != nil || len(kl) < cfg.AutoMinBars {
			continue
		}
		n := 24
		if len(kl) < n {
			n = len(kl)
		}
		var qv float64
		hi, lo := 0.0, 0.0
		for _, b := range kl[len(kl)-n:] {
			qv += toF(b["volume"]) * toF(b["close"])
			if h := toF(b["high"]); h > hi {
				hi = h
			}
			if l := toF(b["low"]); l > 0 && (lo == 0 || l < lo) {
				lo = l
			}
		}
		if cfg.AutoMinRangePct > 0 && lo > 0 {
			if (hi-lo)/lo*100 < cfg.AutoMinRangePct {
				continue
			}
		}
		if cfg.AutoMinQuoteVol > 0 && qv < cfg.AutoMinQuoteVol {
			continue
		}
		// 代币化股票休市时整段 0 成交，加密原生币 7x24 几乎不会。
		// 用 168 根（7 天）零量占比识别，不必维护黑名单。
		win7 := 168
		if len(kl) < win7 {
			win7 = len(kl)
		}
		zero := 0
		for _, b := range kl[len(kl)-win7:] {
			if toF(b["volume"]) <= 0 {
				zero++
			}
		}
		if float64(zero)/float64(win7) > cfg.AutoMaxZeroVol {
			continue
		}
		prev := toF(kl[len(kl)-1-n]["close"])
		cur := toF(kl[len(kl)-1]["close"])
		if prev <= 0 || cur <= 0 {
			continue
		}
		pool = append(pool, cand{sym: s, ret: (cur/prev - 1) * 100})
	}
	if len(pool) == 0 {
		return cfg.Symbols, "auto-fallback"
	}
	sort.SliceStable(pool, func(i, j int) bool {
		switch cfg.AutoRank {
		case "none":
			return i < j
		case "losers":
			return pool[i].ret < pool[j].ret
		default:
			return pool[i].ret > pool[j].ret
		}
	})
	// 粘性：上一轮已入选、且仍在 pool 前 2N 名内的币优先保留。
	// 否则排名每小时抖一位就会把已挂的阶梯单撤掉，白白折腾手续费和成交机会。
	selMu.Lock()
	prev := append([]string(nil), selList...)
	selMu.Unlock()
	rank := make(map[string]int, len(pool))
	for i, c := range pool {
		rank[c.sym] = i
	}
	out := make([]string, 0, top)
	taken := map[string]bool{}
	accept := func(sym string) bool {
		if taken[sym] {
			return false
		}
		if cfg.AutoMinDepth > 0 {
			bid, ask, err := market().GetDepthUsdt(sym, 5)
			if err == nil && bid+ask < cfg.AutoMinDepth {
				return false
			}
		}
		taken[sym] = true
		out = append(out, sym)
		return true
	}
	for _, s := range prev {
		if len(out) >= top {
			break
		}
		if i, ok := rank[s]; ok && i < top*2 {
			accept(s)
		}
	}
	for _, c := range pool {
		if len(out) >= top {
			break
		}
		accept(c.sym)
	}
	if len(out) == 0 {
		return cfg.Symbols, "auto-fallback"
	}
	selMu.Lock()
	selAt, selTop, selList = time.Now(), top, out
	selNote = ""
	selMu.Unlock()
	return append([]string(nil), out...), "auto"
}

// Reselect 清掉本地缓存并强制选币器重建，返回新币池（页面「立即重选」用）。
func Reselect(userID int64) SymbolPool {
	cfg, _ := LoadConfig(userID)
	selMu.Lock()
	selAt, selList, selTop = time.Time{}, nil, 0
	selMu.Unlock()
	if PairRefresh != nil {
		_, _ = PairRefresh()
	}
	scanMu.Lock()
	scanRows, scanKey = nil, ""
	scanMu.Unlock()
	return SymbolPoolOf(cfg)
}

// SymbolPool 是给页面展示的币池快照。
type SymbolPool struct {
	Source    string    `json:"source"`
	Symbols   []string  `json:"symbols"`
	UpdatedAt time.Time `json:"updated_at"`
	Note      string    `json:"note"`
}

func SymbolPoolOf(cfg Config) SymbolPool {
	syms, src := EffectiveSymbols(cfg)
	selMu.Lock()
	note, at := selNote, selAt
	selMu.Unlock()
	if at.IsZero() {
		at = time.Now()
	}
	return SymbolPool{Source: src, Symbols: syms, UpdatedAt: at, Note: note}
}

func symbolPoolSummary(cfg Config) string {
	syms, src := EffectiveSymbols(cfg)
	switch src {
	case "auto":
		return fmt.Sprintf("自动选币 %d 个：%s", len(syms), strings.Join(shortSyms(syms), ","))
	case "auto-fallback":
		return "选币器不可用，已回退手写名单"
	default:
		return "手写名单"
	}
}

func shortSyms(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		out = append(out, strings.TrimSuffix(s, "USDT"))
	}
	return out
}
