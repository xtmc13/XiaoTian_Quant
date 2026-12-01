import json, urllib.request, statistics, sys

B = 'https://fapi.binance.com/fapi/v1/klines?symbol=SOLUSDT&interval='


def fetch(itv, need):
    out, end = [], None
    while len(out) < need:
        u = B + itv + '&limit=1500' + ('&endTime=%d' % end if end else '')
        k = json.load(urllib.request.urlopen(u, timeout=20))
        if not k:
            break
        out = k + out
        end = k[0][0] - 1
    return [{'t': int(x[0]), 'h': float(x[2]), 'l': float(x[3]), 'c': float(x[4])} for x in out]


def ema(v, p):
    m = 2.0 / (p + 1)
    o = [v[0]]
    for i in range(1, len(v)):
        o.append((v[i] - o[-1]) * m + o[-1])
    return o


def hist(c):
    ef, es = ema(c, 12), ema(c, 26)
    d = [a - b for a, b in zip(ef, es)]
    de = ema(d, 9)
    return [(x - y) * 2 for x, y in zip(d, de)]


MS = {'15m': 900000, '1h': 3600000, '5m': 300000}


def signals(bars, lookback=3):
    c = [x['c'] for x in bars]
    ef, es = ema(c, 12), ema(c, 26)
    out = []
    for i in range(30, len(c) - 1):
        if ef[i] > es[i] and c[i] > es[i]:
            sd = 1
        elif ef[i] < es[i] and c[i] < es[i]:
            sd = -1
        else:
            continue
        seg = bars[i - lookback:i]
        if sd == 1 and c[i] > max(x['h'] for x in seg):
            out.append((i, sd, c[i]))
        elif sd == -1 and c[i] < min(x['l'] for x in seg):
            out.append((i, sd, c[i]))
    return out


def run(bars, mon, tf, sig, sl, trig, cb=0.001, rev_min=0.0015):
    idx = {x['t']: i for i, x in enumerate(mon)}
    h = hist([x['c'] for x in mon])
    out = []
    for i, sd, E in sig:
        j0 = idx.get(bars[i]['t'] + MS[tf])
        if j0 is None:
            continue
        peak, ret = 0.0, None
        for j in range(j0, min(j0 + 600, len(mon))):
            q = mon[j]
            if sd == 1:
                fav, adv = (q['h'] - E) / E, (q['l'] - E) / E
            else:
                fav, adv = (E - q['l']) / E, (E - q['h']) / E
            peak = max(peak, fav)
            if adv <= -sl:
                ret = -sl * 100
                break
            if peak >= trig and (peak - adv) >= cb:
                ret = (peak - cb) * 100
                break
            if j > 0:
                rev = (h[j - 1] <= 0 < h[j]) if sd == 1 else (h[j - 1] >= 0 > h[j])
                if rev:
                    p = (q['c'] - E) / E * sd
                    if p >= rev_min:
                        ret = p * 100
                        break
        if ret is None:
            ret = (mon[min(len(mon) - 1, j0 + 599)]['c'] - E) / E * sd * 100
        out.append((bars[i]['t'], ret))
    return out


def stats(rows, cost):
    net = [r - cost / 100.0 for _, r in rows]
    w = [x for x in net if x > 0]
    l = [x for x in net if x <= 0]
    if len(net) < 5:
        return None
    pf = (sum(w) / abs(sum(l))) if w and l else 0.0
    return pf, statistics.mean(net), len(net), len(w) / len(net) * 100


GRID = [(sl, tr) for sl in (0.004, 0.008, 0.015, 0.02) for tr in (0.003, 0.006, 0.013)]


def split_test(tf, bars, mon, cost):
    sig = signals(bars)
    res = {g: run(bars, mon, tf, sig, g[0], g[1]) for g in GRID}
    allt = [t for t, _ in res[GRID[0]]]
    mid = allt[0] + (allt[-1] - allt[0]) / 2
    best, bestpf = None, -9
    for g in GRID:
        m = stats([r for r in res[g] if r[0] < mid], cost)
        if m and m[2] >= 10 and m[0] > bestpf:
            best, bestpf = g, m[0]
    if best is None:
        print(tf, cost, 'train 样本不足', flush=True)
        return
    oos = stats([r for r in res[best] if r[0] >= mid], cost)
    ins = stats([r for r in res[best] if r[0] < mid], cost)
    print('%s cost=%dbp 训练选参 sl=%.1f%% trig=%.1f%% | 训练 PF=%.2f n=%d | 样本外 PF=%.2f n=%d 胜率=%.1f%% 均值=%+.3f%%' % (
        tf, cost, best[0] * 100, best[1] * 100, ins[0], ins[2], oos[0], oos[2], oos[3], oos[1]), flush=True)


b15 = fetch('15m', 2500)
m5 = fetch('5m', 9000)
b1h = fetch('1h', 2500)
m15 = fetch('15m', 10000)
print('data ready', len(b15), len(m5), len(b1h), len(m15), flush=True)
for cost in (10, 7, 4):
    split_test('15m', b15, m5, cost)
    split_test('1h', b1h, m15, cost)
