"""清算瀑布反向接针：用 1m K 线的极端下跌 + 放量 + 主动卖出占比，作为强平瀑布的代理信号。

真实强平流水（!forceOrder@arr / allForceOrders）已不可回溯拉取，这里用可回溯的代理：
  1m 跌幅 <= -2.5σ（60 根滚动波动）
  且成交量 >= 3 × 前 60 根中位数
  且 taker 卖出占比 >= 55%
入场：两种
  A. 瀑布当根收盘后，下一根开盘直接反向
  B. 瀑布后 3 根内出现第一根收涨的 K，收盘反向
止损：瀑布区间极值 - 0.2×ATR(60m)；1R 出一半、2R 出完，60 根未触及按收盘平。
成本：单边 taker 口径，按总成本 10bp / 4bp 两档。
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
             'v': float(x[5]), 'qv': float(x[7]), 'tb': float(x[9])} for x in rows]


def rolling_stats(bars, win=60):
    sig = [0.0] * len(bars)
    medv = [0.0] * len(bars)
    for i in range(1, len(bars)):
        r = (bars[i]['c'] - bars[i - 1]['c']) / bars[i - 1]['c']
        lo = max(1, i - win)
        rets = [(bars[j]['c'] - bars[j - 1]['c']) / bars[j - 1]['c'] for j in range(lo, i + 1)]
        m = sum(rets) / len(rets)
        var = sum((x - m) ** 2 for x in rets) / len(rets)
        sig[i] = var ** 0.5
        vols = [bars[j]['v'] for j in range(lo, i + 1)]
        medv[i] = statistics.median(vols)
    return sig, medv


def atr(bars, p=60):
    tr = [0.0] * len(bars)
    for i in range(1, len(bars)):
        tr[i] = max(bars[i]['h'] - bars[i]['l'],
                    abs(bars[i]['h'] - bars[i - 1]['c']),
                    abs(bars[i]['l'] - bars[i - 1]['c']))
    out, acc = [], 0.0
    for i, v in enumerate(tr):
        acc += v
        if i >= p:
            acc -= tr[i - p]
        out.append(acc / min(i + 1, p))
    return out


def cascades(bars, sig, medv, k=2.5, volx=3.0, sell=0.55):
    res = []
    for i in range(61, len(bars) - 2):
        r = (bars[i]['c'] - bars[i]['o']) / bars[i]['o']
        if sig[i] <= 0:
            continue
        if r > -k * sig[i] * 1.0:
            continue
        if bars[i]['v'] < volx * medv[i] or medv[i] <= 0:
            continue
        taker_buy = bars[i]['tb']
        sell_ratio = 1 - (taker_buy / bars[i]['v']) if bars[i]['v'] > 0 else 0
        if sell_ratio < sell:
            continue
        res.append(i)
    return res


def simulate(bars, idx, a, mode='A', cost_bp=10, horizon=60, r1=1.0, r2=2.0):
    i = idx
    if mode == 'A':
        e = i + 1
    else:
        e = None
        for j in range(i + 1, min(i + 4, len(bars))):
            if bars[j]['c'] > bars[j]['o']:
                e = j
                break
        if e is None:
            return None
    if e >= len(bars) - 2:
        return None
    entry = bars[e]['o'] if mode == 'A' else bars[e]['c']
    lo = min(b['l'] for b in bars[i:e + 1])
    stop = lo - 0.2 * a[i]
    r = entry - stop
    if r <= 0:
        return None
    t1, t2 = entry + r * r1, entry + r * r2
    pnl, w, got1 = 0.0, 0.0, False
    for j in range(e, min(e + horizon, len(bars))):
        if bars[j]['l'] <= stop:
            pnl += (stop - entry) / entry * (1 - w)
            w = 1.0
            break
        if bars[j]['h'] >= t2:
            pnl += (t2 - entry) / entry * (1 - w)
            w = 1.0
            break
        if bars[j]['h'] >= t1 and not got1:
            pnl += (t1 - entry) / entry * 0.5
            w, got1 = 0.5, True
    if w < 1.0:
        j = min(e + horizon, len(bars) - 1)
        pnl += (bars[j]['c'] - entry) / entry * (1 - w)
    return pnl * 100 - cost_bp / 100.0


def stats(rows):
    if len(rows) < 5:
        return None
    win = [x for x in rows if x > 0]
    loss = [x for x in rows if x <= 0]
    pf = (sum(win) / abs(sum(loss))) if win and loss else 0.0
    return len(rows), len(win) / len(rows) * 100, statistics.mean(rows), pf, sum(rows)


def main():
    need = int(sys.argv[1]) if len(sys.argv) > 1 else 43200  # 30 天 1m
    for sym in ('SOLUSDT', 'ETHUSDT', 'BTCUSDT'):
        bars = fetch(sym, '1m', need)
        sig, medv = rolling_stats(bars)
        a = atr(bars)
        idx = cascades(bars, sig, medv)
        days = (bars[-1]['t'] - bars[0]['t']) / 86400000
        print('%s 1m 共 %d 根（%.1f 天），瀑布 %d 次（%.2f 次/天）'
              % (sym, len(bars), days, len(idx), len(idx) / days), flush=True)
        for mode in ('A', 'B'):
            for cost in (10, 4):
                rows = [x for x in (simulate(bars, i, a, mode, cost) for i in idx) if x is not None]
                st = stats(rows)
                if not st:
                    print('  mode%s %dbp 样本不足' % (mode, cost), flush=True)
                    continue
                n, wr, mean, pf, tot = st
                print('  mode%s cost=%dbp 交易=%d 胜率=%.1f%% 均值=%+.3f%% PF=%.2f 累计=%+.1f%%'
                      % (mode, cost, n, wr, mean, pf, tot), flush=True)


if __name__ == '__main__':
    main()
