"""半神背离（半木夏 MACD 13/34）回测：15m，ATR13 结构止损，R 倍数分批止盈。

规则（做多，做空镜像）：
1) MACD 13/34/9 柱状图，只看柱的波峰/波谷，不看金叉死叉；
2) 零轴下方相邻两个波谷连续抬高，且两谷幅度差 ≥ ratio_min（默认 1.2）；
3) 对应 K 线低点连续降低（价格新低、动能不新低）；
4) 第二个波谷确认（其后 span 根）之后，柱第一次收缩的那根收盘 = 关键 K 线；
5) 下一根开盘入场；止损 = 关键 K 线低点 − ATR(13)；
6) 1R 出一半、2R 出剩余，未触及则超时按收盘平。

所有信号只用已收盘数据（pivot 需 span 根确认），不存在前瞻。
"""
import json, sys, time, urllib.request, statistics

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
    return [{'t': int(x[0]), 'o': float(x[1]), 'h': float(x[2]), 'l': float(x[3]), 'c': float(x[4])}
            for x in out]


def ema(v, p):
    m = 2.0 / (p + 1)
    o = [v[0]]
    for i in range(1, len(v)):
        o.append((v[i] - o[-1]) * m + o[-1])
    return o


def macd_hist(c, fast=13, slow=34, sig=9):
    dif = [a - b for a, b in zip(ema(c, fast), ema(c, slow))]
    dea = ema(dif, sig)
    return [(a - b) * 2 for a, b in zip(dif, dea)]


def atr(bars, period=13):
    out = [0.0]
    for i in range(1, len(bars)):
        tr = max(bars[i]['h'] - bars[i]['l'],
                 abs(bars[i]['h'] - bars[i - 1]['c']),
                 abs(bars[i]['l'] - bars[i - 1]['c']))
        out.append(tr)
    res, acc = [], 0.0
    for i, v in enumerate(out):
        acc += v
        if i >= period:
            acc -= out[i - period]
        res.append(acc / min(i + 1, period))
    return res


def pivots(h, span=2):
    lows, highs = [], []
    for i in range(span, len(h) - span):
        seg = h[i - span:i + span + 1]
        if h[i] == min(seg) and h[i] < 0:
            lows.append(i)
        elif h[i] == max(seg) and h[i] > 0:
            highs.append(i)
    return lows, highs


def signals(bars, ratio_min=1.2, span=2, use3=False):
    c = [x['c'] for x in bars]
    h = macd_hist(c)
    lows, highs = pivots(h, span)
    out = []
    for seq, kind in ((lows, 'LONG'), (highs, 'SHORT')):
        for k in range(1, len(seq)):
            i2 = seq[k]
            i1 = seq[k - 1]
            # 动能背离：做多的零下波谷要抬高，做空的零上波峰要降低
            if kind == 'LONG' and not (h[i2] > h[i1]):
                continue
            if kind == 'SHORT' and not (h[i2] < h[i1]):
                continue
            big, small = max(abs(h[i1]), abs(h[i2])), min(abs(h[i1]), abs(h[i2]))
            if small <= 0 or big / small < ratio_min:
                continue
            if kind == 'LONG' and not (bars[i2]['l'] < bars[i1]['l']):
                continue
            if kind == 'SHORT' and not (bars[i2]['h'] > bars[i1]['h']):
                continue
            if use3 and k >= 2:
                i0 = seq[k - 2]
                ok = (h[i0] < h[i1] < h[i2]) if kind == 'LONG' else (h[i0] > h[i1] > h[i2])
                if not ok:
                    continue
            start = i2 + span
            for m in range(start, min(start + 8, len(h) - 2)):
                if abs(h[m]) < abs(h[i2]):
                    out.append({'side': kind, 'key': m, 'entry_i': m + 1})
                    break
    return out


def run(bars, sig, a, cost_pct, horizon=400, r1=1.0, r2=2.0):
    trades = []
    for s in sig:
        m = s['key']
        e_i = s['entry_i']
        if e_i >= len(bars) - 2:
            continue
        entry = bars[e_i]['o']
        stop = bars[m]['l'] - a[m] if s['side'] == 'LONG' else bars[m]['h'] + a[m]
        r = (entry - stop) if s['side'] == 'LONG' else (stop - entry)
        if r <= 0:
            continue
        d = 1 if s['side'] == 'LONG' else -1
        t1, t2 = entry + d * r * r1, entry + d * r * r2
        got1 = False
        pnl, w = 0.0, 0.0
        for j in range(e_i, min(e_i + horizon, len(bars))):
            hi, lo, cl = bars[j]['h'], bars[j]['l'], bars[j]['c']
            hit_stop = (lo <= stop) if d == 1 else (hi >= stop)
            hit1 = (hi >= t1) if d == 1 else (lo <= t1)
            hit2 = (hi >= t2) if d == 1 else (lo <= t2)
            if hit_stop:
                pnl += (stop - entry) / entry * d * (1 - w)
                w = 1.0
                break
            if hit2:
                pnl += (t2 - entry) / entry * d * (1 - w)
                w = 1.0
                break
            if hit1 and not got1:
                pnl += (t1 - entry) / entry * d * 0.5
                w, got1 = 0.5, True
        if w < 1.0:
            j = min(e_i + horizon, len(bars) - 1)
            pnl += (bars[j]['c'] - entry) / entry * d * (1 - w)
        trades.append((s['key'], pnl * 100 - cost_pct / 100.0))
    return trades


def stats(rows):
    if len(rows) < 5:
        return None
    net = [r for _, r in rows]
    win = [x for x in net if x > 0]
    loss = [x for x in net if x <= 0]
    pf = (sum(win) / abs(sum(loss))) if win and loss else 0.0
    return len(net), len(win) / len(net) * 100, statistics.mean(net), pf, sum(net)


def main():
    sym = sys.argv[1] if len(sys.argv) > 1 else 'SOLUSDT'
    itv = sys.argv[2] if len(sys.argv) > 2 else '15m'
    need = int(sys.argv[3]) if len(sys.argv) > 3 else 5000
    bars = fetch(sym, itv, need)
    a = atr(bars)
    span_h = (bars[-1]['t'] - bars[0]['t']) / 3600000
    print('%s %s 共 %d 根（%.1f 天），ATR13 均 %.3f' % (sym, itv, len(bars), span_h / 24, a[-1]), flush=True)
    for use3 in (False, True):
        sig = signals(bars, use3=use3)
        tag = '3 峰' if use3 else '2 峰'
        for cost in (10, 7, 4):
            rows = run(bars, sig, a, cost)
            st = stats(rows)
            if not st:
                print('%s cost=%dbp 样本不足（信号 %d）' % (tag, cost, len(sig)), flush=True)
                continue
            n, wr, mean, pf, tot = st
            print('%s cost=%dbp 信号=%d 成交=%d 胜率=%.1f%% 均值=%+.3f%% PF=%.2f 累计=%+.1f%%'
                  % (tag, cost, len(sig), n, wr, mean, pf, tot), flush=True)


if __name__ == '__main__':
    main()
