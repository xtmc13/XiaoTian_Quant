import sys
sys.path.insert(0, '/home/ubuntu/XiaoTian_Quant/scripts/research')
import semi_backtest as sb


def run_filtered(sym, cost_pct=10):
    bars = sb.fetch(sym, '15m', 5000)
    a = sb.atr(bars)
    sig = sb.signals(bars)
    h1 = sb.fetch(sym, '1h', 2000)
    c1 = [x['c'] for x in h1]
    e50, e200 = sb.ema(c1, 50), sb.ema(c1, 200)
    h1t = [x['t'] for x in h1]

    def h1_state(ts):
        best = None
        for k, t in enumerate(h1t):
            if t + 3600000 <= ts:
                best = k
            else:
                break
        if best is None:
            return None
        return (e50[best] > e200[best]) - (e50[best] < e200[best])

    kept = []
    for s in sig:
        st = h1_state(bars[s['entry_i']]['t'])
        if st is None:
            continue
        if (s['side'] == 'LONG' and st > 0) or (s['side'] == 'SHORT' and st < 0):
            kept.append(s)
    rows = sb.run(bars, kept, a, cost_pct)
    st = sb.stats(rows)
    if not st:
        print('%s 过滤后样本不足（%d 信号）' % (sym, len(kept)), flush=True)
        return
    n, wr, mean, pf, tot = st
    print('%s 15m+1h EMA50/200 同向: 信号 %d->%d 成交=%d 胜率=%.1f%% 均值=%+.3f%% PF=%.2f 累计=%+.1f%%'
          % (sym, len(sig), len(kept), n, wr, mean, pf, tot), flush=True)


for s in ('SOLUSDT', 'ETHUSDT', 'BTCUSDT'):
    for c in (10, 4):
        run_filtered(s, c)
