#!/usr/bin/env bash
# L7 density sweep (milestone M14, A14): add identical one-replica control planes to ONE fixed node, STEP at a time, until a control plane misses the
# Available bound, the node's free memory drops under the safety floor, or MAXN is reached. After every step it settles, then records per control
# plane memory, CPU and disk as the kubelet reports them (summary API, working set), the time from creation to Ready, the node's free memory, and the
# datastore pool's memory (the pool cost per tenant). Everything the sweep created is deleted at the end (also on Ctrl-C).
# Usage: BACKEND=Plain|KubeVirt|Kata SWEEP_NODE=lab-node8 [STEP=5 MAXN=60 BOUND=300 MIN_FREE_MIB=8000 SETTLE=90] hack/lab/density.sh
#   BACKEND=Kata uses KATA_NODE (default lab-node9). BOUND is the Available bound in seconds after creation (use 600 for KubeVirt).
#   STEP_HOOK="<command>" runs after every step with the step's N appended (read-only sampling).
#   MIN_FREE_MIB is the safety floor: the sweep stops BEFORE the node is starved (other pods run there). Writes results/density-<backend>-<time>.{txt,csv}.
set -uo pipefail
cd "$(dirname "$0")"; mkdir -p results
BACKEND="${BACKEND:-Plain}"; . ./backend.sh
NODE="${SWEEP_NODE:-lab-node8}"; [ "$BACKEND" = Kata ] && NODE="$KATA_NODE"; export SWEEP_NODE="$NODE"
STEP="${STEP:-5}"; MAXN="${MAXN:-60}"; BOUND="${BOUND:-300}"; MIN_FREE_MIB="${MIN_FREE_MIB:-8000}"; SETTLE="${SETTLE:-90}"
NS=arcology-density; POOL="${POOL:-lab-pool}"; POOLNS="${POOL}-etcd"; VERSION="${VERSION:-v1.35.5}"
TS=$(date +%Y%m%d-%H%M%S); LOG="results/density-$BACKEND-$TS.txt"; CSV="results/density-$BACKEND-$TS.csv"
say() { echo "$*" | tee -a "$LOG"; }
ctl() { kubectl --request-timeout=60s "$@"; }
# kubelet summary of the sweep node: JSON on stdout
summary() { ctl get --raw "/api/v1/nodes/$NODE/proxy/stats/summary"; }
nodedisk() { ssh_node "$NODE" "df -B1M --output=used /var/lib 2>/dev/null | tail -1" 2>/dev/null | tr -d ' '; }   # used MiB of the filesystem holding /var/lib (Pelagos images and container layers)
ctrlmem() { ctl -n arcology-system top pod --no-headers 2>/dev/null | awk '{gsub("Mi","",$3); if ($3+0>m) m=$3+0} END{print m+0}'; }   # the larger of the two replicas, Mi
poolmem() { # working set of the pool's etcd members (MiB), from each member's node kubelet (metrics-server lags)
  python3 - "$POOLNS" <<'PY'
import json,subprocess,sys
ns=sys.argv[1]
pods=json.loads(subprocess.check_output(["kubectl","-n",ns,"get","pods","-o","json"]))["items"]
by={}
for p in pods: by.setdefault(p["spec"]["nodeName"],set()).add(p["metadata"]["name"])
tot=0
for node,names in by.items():
    S=json.loads(subprocess.check_output(["kubectl","get","--raw",f"/api/v1/nodes/{node}/proxy/stats/summary"]))
    tot+=sum(x.get("memory",{}).get("workingSetBytes",0) for x in S.get("pods",[]) if x["podRef"]["namespace"]==ns and x["podRef"]["name"] in names)
print(round(tot/2**20))
PY
}

say "L7 density sweep, backend $BACKEND on $NODE, step $STEP, max $MAXN, Available bound ${BOUND}s, free-memory floor ${MIN_FREE_MIB}Mi, $(date -Is)"
say "node before: $(ctl get node "$NODE" -o jsonpath='{.status.nodeInfo.kubeletVersion} {.status.nodeInfo.containerRuntimeVersion}'); pods on it: $(ctl get pods -A --field-selector spec.nodeName=$NODE --no-headers | wc -l)"
orig=$(ctl get virtualizedcontrolplanedatastore "$POOL" -o jsonpath='{.spec.maxTenants}'); cur=$(ctl get vcp -A --no-headers 2>/dev/null | wc -l)
cleanup() {
  trap - EXIT INT TERM
  # PRE_CLEANUP="<command>" runs before anything is deleted (the Kata repro captures the failing sandboxes here: /run evidence dies with them)
  [ -n "${PRE_CLEANUP:-}" ] && { say "== pre-cleanup hook: $PRE_CLEANUP"; bash -c "$PRE_CLEANUP" 2>&1 | tail -3 | tee -a "$LOG"; }
  say "== cleanup: deleting the sweep's control planes"
  ctl -n $NS delete vcp --all --wait=false >/dev/null 2>&1
  s=$(date +%s); while [ "$(ctl -n $NS get vcp --no-headers 2>/dev/null | wc -l)" != 0 ] && [ $(( $(date +%s) - s )) -lt 1800 ]; do sleep 5; done
  say "deleted in $(( $(date +%s) - s ))s; leftover objects in $NS: $(ctl -n $NS get all,cm,secret,svc,pdb --no-headers 2>/dev/null | grep -vc kube-root-ca)"
  ctl delete ns $NS --wait=false >/dev/null 2>&1
  ctl patch virtualizedcontrolplanedatastore "$POOL" --type merge -p "{\"spec\":{\"maxTenants\":$orig}}" >/dev/null 2>&1
  say "pool maxTenants back to $orig; log: $LOG, table: $CSV"
}
trap cleanup EXIT INT TERM
ctl patch virtualizedcontrolplanedatastore "$POOL" --type merge -p "{\"spec\":{\"maxTenants\":$((cur + MAXN + 5))}}" >/dev/null
ctl create ns $NS --dry-run=client -o yaml | ctl apply -f - >/dev/null
echo "n,node_free_mib,node_cpu_m,pod_mem_mib,pod_cpu_m,node_disk_per_cp_mib,pool_mem_mib,ready_p50_s,ready_max_s,ready,controller_mem_mib,cpu_psi_some_avg10" > "$CSV"
disk0=$(nodedisk); base_pool=$(poolmem); say "pool memory before: ${base_pool}Mi across $(ctl -n "$POOLNS" get pods --no-headers | wc -l) members; tenants already in the pool: $cur"
V=$(virt_block); n=0; stopped=""
while [ "$n" -lt "$MAXN" ] && [ -z "$stopped" ]; do
  from=$((n + 1)); to=$((n + STEP)); [ "$to" -gt "$MAXN" ] && to=$MAXN
  for i in $(seq "$from" "$to"); do cat <<YAML
---
apiVersion: arcology.skeptomai.com/v1alpha1
kind: VirtualizedControlPlane
metadata: {name: dn-$i, namespace: $NS}
spec:
  version: $VERSION
  replicas: 1
  virtualization: $V
  dataStoreRef: {name: $POOL, deletePolicy: Delete}
  network: {podCIDR: 10.244.0.0/16, serviceCIDR: 10.96.0.0/12, serviceType: ClusterIP}
YAML
  done | ctl apply -f - >/dev/null || { say "FAIL  could not create control planes $from..$to"; stopped=apply; break; }
  s=$(date +%s); ready=0
  while [ $(( $(date +%s) - s )) -lt "$BOUND" ]; do
    ready=$(ctl -n $NS get vcp --no-headers 2>/dev/null | awk '$2=="True"{n++} END{print n+0}'); [ "$ready" -ge "$to" ] && break; sleep 5
  done
  if [ "$ready" -lt "$to" ]; then
    say "STOP  at N=$to: only $ready of $to Ready ${BOUND}s after creating $from..$to (not Available: $(ctl -n $NS get vcp --no-headers | awk '$2!="True"{print $1}' | tr '\n' ' '))"; stopped=bound
    # why: the scheduler's own message for the pending pods (CPU or memory REQUESTS can run out long before real usage does), and the node's request totals
    say "  scheduler says: $(ctl -n $NS get events --field-selector reason=FailedScheduling -o jsonpath='{range .items[*]}{.message}{"\n"}{end}' 2>/dev/null | sed 's/^[0-9]*\/[0-9]* nodes are available: //' | sort | uniq -c | sort -rn | head -3 | tr '\n' ';')"
    say "  node requests: $(ctl describe node "$NODE" | awk '/^  cpu /{c=$2" ("$3")"} /^  memory /{m=$2" ("$3")"} /^  pods /{p=$2" ("$3")"} END{print "cpu "c", memory "m", pods "p}')"
  else n=$to; fi
  # node CPU pressure (PSI some avg10) at the moment the step reached Ready/bound, before the settle (run D wants the knee, not the idle value)
  psi=$(ssh_node "$NODE" "awk '/^some/{split(\$2,a,\"=\"); print a[2]}' /proc/pressure/cpu" 2>/dev/null | tail -1); psi="${psi:-NA}"
  [ -n "${STEP_HOOK:-}" ] && bash -c "$STEP_HOOK $to" >/dev/null 2>&1   # optional per-step hook (run E/F limits sampling); never fails the sweep
  sleep "$SETTLE"
  # the sample: what the kubelet says about this node and the pods of the sweep namespace
  ctl get vcp -n $NS -o json > "results/.dn-vcp.json"; summary > "results/.dn-sum.json" || say "warn: node summary unavailable"
  row=$(python3 - "$NS" <<'PY'
import json,sys,datetime
ns=sys.argv[1]
S=json.load(open('results/.dn-sum.json')); V=json.load(open('results/.dn-vcp.json'))
pods=[p for p in S.get('pods',[]) if p['podRef']['namespace']==ns]
mem=sum(p.get('memory',{}).get('workingSetBytes',0) for p in pods); cpu=sum(p.get('cpu',{}).get('usageNanoCores',0) for p in pods)
dsk=sum(p.get('ephemeral-storage',{}).get('usedBytes',0) for p in pods)
nd=S['node']; free=nd['memory'].get('availableBytes',0)/2**20; ncpu=nd['cpu'].get('usageNanoCores',0)/1e6
ts=lambda s: datetime.datetime.strptime(s,'%Y-%m-%dT%H:%M:%SZ').replace(tzinfo=datetime.timezone.utc).timestamp()
d=[]; r=0
for it in V['items']:
    c=[c for c in it.get('status',{}).get('conditions',[]) if c['type']=='Ready']
    if c and c[0]['status']=='True': r+=1; d.append(ts(c[0]['lastTransitionTime'])-ts(it['metadata']['creationTimestamp']))
d.sort(); n=max(r,1)
print(f"{r},{free:.0f},{ncpu:.0f},{mem/2**20/n:.0f},{cpu/1e6/n:.1f},{dsk/2**20/n:.0f},,{(d[len(d)//2] if d else 0):.0f},{(d[-1] if d else 0):.0f},{r}")
PY
)
  pm=$(poolmem); cm=$(ctrlmem); dn=$(nodedisk)
  row=$(echo "$row" | awk -F, -v pm="$pm" -v cm="$cm" -v d="$(( ${dn:-0} - ${disk0:-0} ))" 'BEGIN{OFS=","}{$7=pm; $6=sprintf("%.0f", d/($1>0?$1:1)); $11=cm; print}'); row="$row,$psi"; echo "$row" >> "$CSV"
  say "N=$(echo "$row" | cut -d, -f1) Ready: node free $(echo "$row" | cut -d, -f2)Mi, per control plane $(echo "$row" | cut -d, -f4)Mi / $(echo "$row" | cut -d, -f5)m CPU / $(echo "$row" | cut -d, -f6)Mi node disk, controller $(echo "$row" | cut -d, -f11)Mi, pool $(echo "$row" | cut -d, -f7)Mi, time to Ready p50 $(echo "$row" | cut -d, -f8)s max $(echo "$row" | cut -d, -f9)s, cpu PSI some avg10 $psi"
  free=$(echo "$row" | cut -d, -f2)
  if [ -z "$stopped" ] && [ "${free%.*}" -lt "$MIN_FREE_MIB" ]; then say "STOP  at N=$n: node free memory ${free}Mi is under the floor ${MIN_FREE_MIB}Mi (safety stop, the node was not exhausted)"; stopped=floor; fi
done
[ -z "$stopped" ] && say "STOP  reached MAXN=$MAXN without a failure or the floor"
rm -f results/.dn-vcp.json results/.dn-sum.json
say "== result: $n control planes Available on $NODE ($BACKEND), stop reason: ${stopped:-maxn}"
cat "$CSV" | tee -a "$LOG" >/dev/null
