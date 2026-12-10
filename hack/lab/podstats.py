"""Sum memory (working set, MiB) and CPU (millicores) of the pods of one namespace from a kubelet stats summary JSON file.
Usage: podstats.py SUMMARY.json NAMESPACE [EXCLUDE_PREFIX]   Prints: "<mem_mib> <cpu_m> <pods>"."""
import json, sys
S = json.load(open(sys.argv[1])); ns = sys.argv[2]; ex = sys.argv[3] if len(sys.argv) > 3 else None
mem = cpu = n = 0
for p in S.get("pods", []):
    if p["podRef"]["namespace"] != ns or (ex and p["podRef"]["name"].startswith(ex)): continue
    n += 1; mem += p.get("memory", {}).get("workingSetBytes", 0); cpu += p.get("cpu", {}).get("usageNanoCores", 0)
print(round(mem / 2**20), round(cpu / 1e6, 1), n)
