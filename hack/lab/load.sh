#!/usr/bin/env bash
# L7 controller load (milestone M13): create N Plain control planes at once on the lab pool and measure the controller: time until all are Ready,
# reconcile latency (histogram delta, 50th and 95th percentile), peak CPU and memory of the leading replica, and the controller's request rate to
# the API server. Then delete them all and time that. Usage: N=20 hack/lab/load.sh    (own namespace arcology-load; the pool's maxTenants is
# raised for the run and put back afterwards). Needs the ServiceAccount arcology-lab-ci (cluster-admin) only to read the metrics endpoint.
set -uo pipefail
cd "$(dirname "$0")"; mkdir -p results
N="${N:-20}"; NS=arcology-load; POOL=lab-pool; SYS=arcology-system; VERSION="${VERSION:-v1.35.5}"
LOG="results/load-$N-$(date +%Y%m%d-%H%M%S).txt"
say() { echo "$*" | tee -a "$LOG"; }
ctl() { kubectl --request-timeout=60s "$@"; }
holder() { ctl -n $SYS get lease f19ffbe2.skeptomai.com -o jsonpath='{.spec.holderIdentity}' | sed 's/_.*//'; }
scrape() { # scrape <outfile>: the leader's /metrics through a port-forward with a short-lived token
  local pod tok; pod=$(holder); tok=$(ctl -n arcology-ci create token arcology-lab-ci --duration=600s)
  kubectl -n $SYS port-forward "pod/$pod" 18443:8443 >/dev/null 2>&1 & local pf=$!; sleep 3
  curl -sk -H "Authorization: Bearer $tok" https://localhost:18443/metrics > "$1"; kill $pf 2>/dev/null; wait $pf 2>/dev/null
  [ -s "$1" ]
}
say "L7 controller load, N=$N, $(date -Is)"
orig=$(ctl get virtualizedcontrolplanedatastore $POOL -o jsonpath='{.spec.maxTenants}'); cur=$(ctl get vcp -A --no-headers 2>/dev/null | wc -l)
ctl patch virtualizedcontrolplanedatastore $POOL --type merge -p "{\"spec\":{\"maxTenants\":$((cur + N + 5))}}" >/dev/null
ctl create ns $NS --dry-run=client -o yaml | ctl apply -f - >/dev/null
T=$(mktemp -d); scrape "$T/a.prom" || { say "FAIL  could not read the metrics endpoint"; exit 1; }
leader=$(holder); say "leader: $leader; tenants before: $cur"
( while true; do ctl -n $SYS top pod "$leader" --no-headers 2>/dev/null | awk '{c=$2+0; m=$3+0; print c, m}'; sleep 10; done ) > "$T/top.txt" & TOP=$!
s=$(date +%s)
for i in $(seq 1 "$N"); do cat <<YAML
---
apiVersion: arcology.skeptomai.com/v1alpha1
kind: VirtualizedControlPlane
metadata: {name: ld-$i, namespace: $NS}
spec:
  version: $VERSION
  replicas: 1
  virtualization: {backend: Plain, plain: {nodeSelector: {node-class: performance}}}
  dataStoreRef: {name: $POOL, deletePolicy: Delete}
  network: {podCIDR: 10.244.0.0/16, serviceCIDR: 10.96.0.0/12, serviceType: ClusterIP}
YAML
done | ctl apply -f - >/dev/null
ready() { ctl -n $NS get vcp --no-headers 2>/dev/null | awk '$2=="True"{n++} END{print n+0}'; }
while [ $(( $(date +%s) - s )) -lt 2400 ]; do r=$(ready); [ "$r" = "$N" ] && break; sleep 10; done
t=$(( $(date +%s) - s )); r=$(ready)
[ "$r" = "$N" ] && say "PASS  $N control planes Ready in ${t}s" || say "FAIL  only $r of $N Ready after ${t}s"
sleep 60; scrape "$T/b.prom"
kill $TOP 2>/dev/null; wait $TOP 2>/dev/null
python3 - "$T/a.prom" "$T/b.prom" "$T/top.txt" "$t" <<'PY' | tee -a "$LOG"
import sys,re,collections
def parse(p):
    d=collections.defaultdict(float)
    for l in open(p):
        if l.startswith('#') or not l.strip(): continue
        m=re.match(r'^([a-zA-Z_:][a-zA-Z0-9_:]*)(\{.*\})?\s+(\S+)',l)
        if m:
            try: d[(m.group(1),m.group(2) or '')]+=float(m.group(3))
            except: pass
    return d
a,b=parse(sys.argv[1]),parse(sys.argv[2]); win=float(sys.argv[4])+60
buckets=collections.defaultdict(float)
for (n,l),v in b.items():
    if n=='controller_runtime_reconcile_time_seconds_bucket' and 'controller="virtualizedcontrolplane"' in l:
        le=re.search(r'le="([^"]+)"',l).group(1); buckets[float('inf') if le=='+Inf' else float(le)]+=v-a.get((n,l),0)
def q(p):
    tot=buckets.get(float('inf'),0)
    if not tot: return None
    for le in sorted(buckets):
        if buckets[le]>=p*tot: return le
cnt=buckets.get(float('inf'),0)
print(f"reconciles during the run: {int(cnt)}; latency p50 <= {q(0.5)}s, p95 <= {q(0.95)}s")
hosts=collections.defaultdict(float)
for (n,l),v in b.items():
    if n=='rest_client_requests_total':
        h=re.search(r'host="([^"]*)"',l); hosts[h.group(1) if h else '?']+=v-a.get((n,l),0)
mgmt=sum(v for h,v in hosts.items() if h.startswith('10.43.0.1') or h.startswith('kubernetes'))
tenants=sum(hosts.values())-mgmt
print(f"controller requests in {int(win)}s: to the management API server {int(mgmt)} = {mgmt/win:.1f} per second (client limit set by --kube-api-qps, default 50, burst 100); to tenant API servers {int(tenants)} = {tenants/win:.1f} per second")
errs=sum(v-a.get((n,l),0) for (n,l),v in b.items() if n=='controller_runtime_reconcile_errors_total' and 'virtualizedcontrolplane"' in l)
print(f"reconcile errors during the run: {int(errs)}")
rows=[tuple(map(float,l.split())) for l in open(sys.argv[3]) if l.strip()]
if rows: print(f"leader peak CPU {max(r[0] for r in rows):.0f}m, peak memory {max(r[1] for r in rows):.0f}Mi (samples every 10 s, metrics-server delayed)")
PY
nodes=$(ctl -n $NS get pods -o jsonpath='{range .items[*]}{.spec.nodeName}{"\n"}{end}' | sort | uniq -c | tr '\n' ' '); say "tenant pods per node: $nodes"
s=$(date +%s); ctl -n $NS delete vcp --all --wait=false >/dev/null
while [ "$(ctl -n $NS get vcp --no-headers 2>/dev/null | wc -l)" != 0 ] && [ $(( $(date +%s) - s )) -lt 1200 ]; do sleep 5; done
say "all control planes deleted in $(( $(date +%s) - s ))s"
orph() { ctl -n $NS get all,cm,secret,svc,pdb --no-headers 2>/dev/null | grep -v kube-root-ca | wc -l; }
s=$(date +%s); while [ "$(orph)" != 0 ] && [ $(( $(date +%s) - s )) -lt 300 ]; do sleep 5; done
[ "$(orph)" = 0 ] && say "PASS  no orphans left, gone $(( $(date +%s) - s ))s after the control planes" || say "FAIL  $(orph) orphan objects left in $NS after 300s"
ctl delete ns $NS --wait=false >/dev/null; ctl patch virtualizedcontrolplanedatastore $POOL --type merge -p "{\"spec\":{\"maxTenants\":$orig}}" >/dev/null
rm -rf "$T"; say "log: $LOG"
