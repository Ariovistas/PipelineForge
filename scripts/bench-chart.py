#!/usr/bin/env python3
"""Draw docs/benchmarks.svg from `pfctl --json bench` output on stdin.

Each scenario gets one row: a bar for the measured p95 and a tick for the
plan's target, on a log scale so both fit. No third-party packages.
"""
import json
import math
import sys

rows = json.load(sys.stdin)
W, LEFT, RIGHT, ROW, TOP = 760, 230, 40, 58, 64
lo, hi = 0.1, 1000.0
span = W - LEFT - RIGHT


def x(ms):
    ms = min(max(ms, lo), hi)
    return LEFT + span * (math.log10(ms) - math.log10(lo)) / (math.log10(hi) - math.log10(lo))


H = TOP + ROW * len(rows) + 46
out = [f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {W} {H}" width="{W}" height="{H}" font-family="Inter, Segoe UI, Arial, sans-serif">',
       f'<rect width="{W}" height="{H}" rx="10" fill="#ffffff" stroke="#dbe2ea"/>',
       '<text x="24" y="34" font-size="16" font-weight="600" fill="#0f1b2d">p95 latency vs the plan\'s targets</text>',
       '<text x="24" y="52" font-size="12" fill="#5b6b80">milliseconds, log scale · bar = measured p95 · dark tick = target</text>']
for t in (0.1, 1, 10, 100, 1000):
    gx = x(t)
    out.append(f'<line x1="{gx:.1f}" y1="{TOP}" x2="{gx:.1f}" y2="{TOP + ROW * len(rows)}" stroke="#eef2f6"/>')
    out.append(f'<text x="{gx:.1f}" y="{TOP + ROW * len(rows) + 18}" font-size="11" fill="#5b6b80" text-anchor="middle">{t:g}</text>')
for i, r in enumerate(rows):
    y = TOP + i * ROW + 14
    p95, tgt = r["p95_ms"], r["target_p95_ms"]
    out.append(f'<text x="24" y="{y + 13}" font-size="13" fill="#0f1b2d">{r["name"]}</text>')
    out.append(f'<text x="24" y="{y + 29}" font-size="11" fill="#5b6b80">n={r["n"]} · p50 {r["p50_ms"]:.2f} ms</text>')
    out.append(f'<rect x="{LEFT}" y="{y + 4}" width="{x(p95) - LEFT:.1f}" height="18" rx="3" fill="#2f6fde"/>')
    out.append(f'<text x="{x(p95) + 6:.1f}" y="{y + 17}" font-size="12" fill="#0f1b2d">{p95:.2f} ms</text>')
    out.append(f'<line x1="{x(tgt):.1f}" y1="{y - 2}" x2="{x(tgt):.1f}" y2="{y + 28}" stroke="#0f1b2d" stroke-width="2.5"/>')
    out.append(f'<text x="{x(tgt):.1f}" y="{y + 40}" font-size="11" fill="#0f1b2d" text-anchor="middle">target {tgt:g}</text>')
out.append('</svg>')
print("\n".join(out))
