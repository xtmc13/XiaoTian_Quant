"""清算瀑布反向接针 v2：双向 + 高阈值 + 趋势闸门。

代理定义（1m）：
  向下瀑布：1m 跌幅 <= -kσ(60)，量 >= volx×中位量，taker 卖出占比>=55%  → 反向做多
  向上瀑布：1m 涨幅 >= +kσ(60)，量 >= volx×中位量，taker 买入占比>=55%  → 反向做空
可选趋势闸门：只在 1h EMA200 同向（做多需价在 EMA200 上方；做空需在下方）
"""
import json, sys, statistics, urllib.request

B = 'https://fapi.binance.com/fapi/v1/klines?symbol=%s&interval=%s&limit=1500'


def fetch(sym, itv, need):
    out, end = [], None
    while len(out) < need:
        u = (B % (sym, itv)) + ('&endTime=%d' % end if end else '')
        b = json.load(urllib.request.urlopen(u, timeout=25))
        if not b:
            break
        out = b + out
        end = b[0][0] - 1
    rows = out[-need:]
    return [{'t': int(x[0]), 'o': float(x[1]), 'h': float(x[2]), 'l': float(x[3]), 'c': float(x[4]),
             'v': float(x[5]), 'tb': float(x[9])} for x in rows]


def rolling(bars, win=60):
    sig = [0.0] * len(bars)
    medv = [0.0] * len(bars)
    rets = [0.0] + [(bars[i]['c'] - bars[i - 1]['c']) / bars[i - 1]['c'] for i in range(1, len(bars))]
    for i in range(1, len(bars)):
        lo = max(1, i - win)
        seg = rets[lo:i + 1]
        m = sum(seg) / len(seg)
        sig[i] = (sum((x - m) ** 2 for x in seg) / len(seg)) ** 0.5
        medv[i] = statistics.median([bars[j]['v'] for j in range(lo, i + 1)])
    return sig, medv


def atr(bars, p=60):
    tr = [0.0] * len(bars)
    for i in range(1, len(bars)):
        tr[i] = max(bars[i]['h'] - bars[i]['l'], abs(bars[i]['h'] - bars[i - 1]['c']), abs(bars[i]['l'] - bars[i - 1]['c']))
    out, acc = [], 0.0
    for i, v in enumerate(tr):
        acc += v
        if i >= p:
            acc -= tr[i - p]
        out.append(acc / min(i + 1, p))
    return out


def ema(v, p):
    m = 2.0 / (p + 1)
    o = [v[0]]
    for i in range(1, len(v)):
        o.append((v[i] - o[-1]) * m + o[-1])
    return o


def find(bars, sig, medv, k, volx):
    res = []
    for i in range(61, len(bars) - 2):
        if sig[i] <= 0 or medv[i] <= 0 or bars[i]['v'] < volx * medv[i]:
            continue
        r = (bars[i]['c'] - bars[i]['o']) / bars[i]['o']
        buy_ratio = bars[i]['tb'] / bars[i]['v'] if bars[i]['v'] > 0 else 0
        if r <= -k * sig[i] and (1 - buy_ratio) >= 0.55:
            res.append((i, 1))
        elif r >= k * sig[i] and buy_ratio >= 0.55:
            res.append((i, -1))
    return res


def trend_at(h1, ts):
    i = None
    for j, b in enumerate(h1):
        if b['t'] + 3600000 <= ts:
            i = j
        else:
            break
    return None if i is None else i


def simulate(bars, a, idx, side, mode, cost_bp, horizon=60):
    i = idx
    if mode == 'A':
        e = i + 1
    else:
        e = None
        for j in range(i + 1, min(i + 4, len(bars))):
            if (bars[j]['c'] > bars[j]['o']) if side == 1 else (bars[j]['c'] < bars[j]['o']):
                e = j
                break
        if e is None:
            return None
    if e >= len(bars) - 2:
        return None
    entry = bars[e]['o'] if mode == 'A' else bars[e]['c']
    if side == 1:
        stop = min(b['l'] for b in bars[i:e + 1]) - 0.2 * a[i]
        r = entry - stop
    else:
        stop = max(b['h'] for b in bars[i:e + 1]) + 0.2 * a[i]
        r = stop - entry
    if r <= 0:
        return None
    t1 = entry + side * r
    t2 = entry + side * 2 * r
    pnl, w, got1 = 0.0, 0.0, False
    for j in range(e, min(e + horizon, len(bars))):
        hit_stop = bars[j]['l'] <= stop if side == 1 else bars[j]['h'] >= stop
        hit1 = bars[j]['h'] >= t1 if side == 1 else bars[j]['l'] <= t1
        hit2 = bars[j]['h'] >= t2 if side == 1 else bars[j]['l'] <= t2
        if hit_stop:
            pnl += (stop - entry) / entry * side * (1 - w)
            w = 1.0
            break
        if hit2:
            pnl += (t2 - entry) / entry * side * (1 - w)
            w = 1.0
            break
        if hit1 and not got1:
            pnl += (t1 - entry) / entry * side * 0.5
            w, got1 = 0.5, True
    if w < 1.0:
        j = min(e + horizon, len(bars) - 1)
        pnl += (bars[j]['c'] - entry) / entry * side * (1 - w)
    return pnl * 100 - cost_bp / 100.0


def stats(rows):
    if len(rows) < 5:
        return None
    win = [x for x in rows if x > 0]
    loss = [x for x in rows if x <= 0]
    pf = (sum(win) / abs(sum(loss))) if win and loss else 0.0
    return len(rows), len(win) / len(rows) * 100, statistics.mean(rows), pf, sum(rows)


def main():
    need = int(sys.argv[1]) if len(sys.argv) > 1 else 43200
    k = float(sys.argv[2]) if len(sys.argv) > 2 else 4.0
    volx = float(sys.argv[3]) if len(sys.argv) > 3 else 5.0
    for sym in ('SOLUSDT', 'ETHUSDT', 'BTCUSDT'):
        bars = fetch(sym, '1m', need)
        h1 = fetch(sym, '1h', 1200)
        c1 = [b['c'] for b in h1]
        e200 = ema(c1, 200)
        sig, medv = rolling(bars)
        a = atr(bars)
        idx = find(bars, sig, medv, k, volx)
        days = (bars[-1]['t'] - bars[0]['t']) / 86400000
        downs = sum(1 for _, s in idx if s == 1)
        print('%s 共 %d 根（%.1f 天）k=%.1f volx=%.1f 瀑布=%d（多 %d / 空 %d，%.2f 次/天）'
              % (sym, len(bars), days, k, volx, len(idx), downs, len(idx) - downs, len(idx) / days), flush=True)
        for mode in ('A', 'B'):
            rows_all, rows_f = [], []
            for i, side in idx:
                p = simulate(bars, a, i, side, mode, 10)
                if p is None:
                    continue
                rows_all.append(p)
                ti = trend_at(h1, bars[i]['t'])
                if ti is None:
                    continue
                up = e200[ti] > 0 and bars[i]['c'] > e200[ti]
                if (side == 1 and up) or (side == -1 and not up):
                    rows_f.append(p)
            st = stats(rows_all)
            sf = stats(rows_f)
            if st:
                print('  mode%s 全部: 交易=%d 胜率=%.1f%% 均值=%+.3f%% PF=%.2f' % (mode, st[0], st[1], st[2], st[3]), flush=True)
            if sf:
                print('  mode%s 趋势闸门: 交易=%d 胜率=%.1f%% 均值=%+.3f%% PF=%.2f' % (mode, sf[0], sf[1], sf[2], sf[3]), flush=True)


if __name__ == '__main__':
    main()
