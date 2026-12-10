#!/usr/bin/env python3
"""Summarize loadgen JSON results.

For each result file: per operation, the request count and errors summed over tenants, the median
across tenants of each tenant's p50 and p99, the worst tenant's p99, and the overall maximum.
If a run had a noisy tenant (a tenant whose configured rate or payload differs from the rest), the
noisy tenant is reported separately and the summary covers only the normal tenants.

Usage: summarize.py results/load-*.json
"""
import json
import statistics
import sys

OPS = ["create", "get", "update", "list", "delete", "watch_lag"]


def load(path):
    with open(path) as f:
        return json.loads(f.read())


def split_tenants(doc):
    tenants = doc["tenants"]
    cfgs = {tid: (t["config"]["rate"], t["config"]["payload"], t["config"]["workers"]) for tid, t in tenants.items()}
    common = max(set(cfgs.values()), key=list(cfgs.values()).count)
    normal = {tid: t for tid, t in tenants.items() if cfgs[tid] == common}
    noisy = {tid: t for tid, t in tenants.items() if cfgs[tid] != common}
    return normal, noisy


def error_codes(op, tenants):
    total = {}
    for x in tenants.values():
        for k, v in (x[op].get("codes") or {}).items():
            total[k] = total.get(k, 0) + v
    return ", ".join("%s x%d" % (k, v) for k, v in sorted(total.items()))


def row(op, tenants):
    p50s = [t[op]["p50_ms"] for t in tenants.values() if t[op]["count"]]
    p99s = [t[op]["p99_ms"] for t in tenants.values() if t[op]["count"]]
    count = sum(t[op]["count"] for t in tenants.values())
    errs = sum(t[op]["errors"] for t in tenants.values())
    mx = max([t[op]["max_ms"] for t in tenants.values()] or [0])
    if not p50s:
        return "%-10s %8d %6d %10s %10s %10s %10s" % (op, count, errs, "-", "-", "-", "-")
    return "%-10s %8d %6d %10.1f %10.1f %10.1f %10.1f" % (
        op, count, errs, statistics.median(p50s), statistics.median(p99s), max(p99s), mx)


def timeline_summary(doc):
    tline = doc.get("timeline") or []
    if not tline:
        return
    secs = len(tline)
    err_secs = [x for x in tline if x["errors"] > 0]
    means = sorted(x["mean_ms"] for x in tline if x["ops"] - x["errors"] > 0)
    base = means[len(means) // 2] if means else 0
    slow = [x for x in tline if x["mean_ms"] > max(3 * base, base + 50)]
    print("timeline: %d seconds, median of per-second mean latency %.1f ms" % (secs, base))
    if err_secs:
        print("   seconds with errors: %d (t=%d..%d), total errors %d" % (
            len(err_secs), err_secs[0]["t"], err_secs[-1]["t"], sum(x["errors"] for x in err_secs)))
    else:
        print("   seconds with errors: none")
    if slow:
        print("   slow seconds (mean over 3x median): %d, worst mean %.0f ms at t=%d, worst single request %.0f ms" % (
            len(slow), max(x["mean_ms"] for x in slow), max(slow, key=lambda x: x["mean_ms"])["t"],
            max(x["max_ms"] for x in tline)))
    else:
        print("   slow seconds: none; worst single request %.0f ms" % max(x["max_ms"] for x in tline))


def main():
    for path in sys.argv[1:]:
        doc = load(path)
        normal, noisy = split_tenants(doc)
        print("\n== %s  (%d tenants, %.0f s measured)" % (doc.get("label") or path, doc["tenants_count"], doc["duration_s"]))
        print("%-10s %8s %6s %10s %10s %10s %10s" % ("op", "count", "errors", "p50 med", "p99 med", "p99 worst", "max ms"))
        for op in OPS:
            line = row(op, normal)
            codes = error_codes(op, normal)
            print(line + ("   errors: " + codes if codes else ""))
        if noisy:
            for tid, t in noisy.items():
                cfg = t["config"]
                print("-- noisy tenant %s (rate %s, workers %s, payload %s B):" % (tid, cfg["rate"], cfg["workers"], cfg["payload"]))
                for op in OPS:
                    print(row(op, {tid: t}))
        timeline_summary(doc)


if __name__ == "__main__":
    main()
