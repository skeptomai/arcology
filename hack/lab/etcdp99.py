"""p99 (ms) of the observations between two scrapes of an etcd /metrics text for one histogram.
Usage: etcdp99.py PREV.txt CUR.txt METRIC    (PREV may be missing: then the whole histogram is used). Prints a number, or NA."""
import re, sys
def buckets(path, metric):
    b = {}
    try:
        for l in open(path):
            if l.startswith(metric + "_bucket"):
                m = re.search(r'le="([^"]+)"\}\s+([0-9.e+]+)', l)
                if m: b[float(m.group(1)) if m.group(1) != "+Inf" else float("inf")] = float(m.group(2))
    except OSError: pass
    return b
prev = buckets(sys.argv[1], sys.argv[3]); cur = buckets(sys.argv[2], sys.argv[3])
d = {le: cur[le] - prev.get(le, 0) for le in cur}
tot = d.get(float("inf"), 0)
if tot <= 0: print("NA"); sys.exit()
for le in sorted(d):
    if d[le] >= 0.99 * tot: print(round(le * 1000, 1) if le != float("inf") else "inf"); break
