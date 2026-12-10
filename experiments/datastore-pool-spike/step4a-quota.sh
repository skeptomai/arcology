#!/usr/bin/env bash
# Step 4a of the datastore pool spike: quota exhaustion in a shared etcd pool.
# One tenant fills its own prefix until etcd's single, pool-wide size quota trips. Questions:
#   - does an innocent tenant lose write access?   (blast radius)
#   - can a tenant clear the pool alarm?           (alarm disarm was allowed in step 2)
#   - what does recovery take, and who can do it?
# Needs step 1 and step 2 done, and the 64 MiB quota in manifests/10-etcd-pool.yaml.
set -uo pipefail
NS=spike-dspool
POD=etcd-0
BASE=(etcdctl --endpoints=https://localhost:2379 --cacert=/certs/ca.crt)
PAYLOAD="$(mktemp)"; trap 'rm -f "$PAYLOAD"' EXIT
head -c 1000000 /dev/zero | tr '\0' x > "$PAYLOAD"      # 1 MB value

# The etcd client prints JSON "level":"warn" retry lines on failures; drop them so only the
# human-readable result (or "Error: ...") remains, one clean line per outcome.
quiet() { grep -v '"level":"warn"' | grep -v '^command terminated'; }
as()  { local w="$1"; shift; timeout 40 kubectl -n "$NS" exec "$POD" -- "${BASE[@]}" --cert="/certs/$w.crt" --key="/certs/$w.key" "$@" 2>&1 | quiet; }
asi() { local w="$1"; shift; timeout 40 kubectl -n "$NS" exec -i "$POD" -- "${BASE[@]}" --cert="/certs/$w.crt" --key="/certs/$w.key" "$@" 2>&1 < "$PAYLOAD" | quiet; }
status() {
  timeout 40 kubectl -n "$NS" exec "$POD" -- "${BASE[@]}" --cert=/certs/root.crt --key=/certs/root.key endpoint status --cluster -w json 2>/dev/null |
    python3 -I -c 'import json,sys
for e in json.load(sys.stdin):
    st=e["Status"]; host=e["Endpoint"].split("//")[1].split(".")[0]
    print("   %-7s db size %6.1f MB, in use %6.1f MB, alarms/errors: %s" % (host, st["dbSize"]/1e6, st["dbSizeInUse"]/1e6, st.get("errors") or "none"))'
}
now() { date +%s; }

echo "== before"; status
echo "== tenant-1 fills /tenant-1/fill/ with 1 MB values until the pool refuses writes"
n=0
for i in $(seq 1 200); do
  out="$(asi tenant-1 put "/tenant-1/fill/$i")"
  if grep -qi "space exceeded" <<<"$out"; then echo "   pool refused write number $i (after $n accepted)"; break; fi
  n=$((n+1))
done
echo "   tenant-1 wrote $n values of 1 MB"
status
echo "== alarms (as root)"; as root alarm list

echo "== effect on an innocent tenant"
echo "   tenant-2 writes its own key:  $(as tenant-2 put /tenant-2/registry/after-fill hello | head -1)"
echo "   tenant-3 writes its own key:  $(as tenant-3 put /tenant-3/registry/after-fill hello | head -1)"
echo "   tenant-2 reads its own key:   $(as tenant-2 get /tenant-2/registry/a --print-value-only | head -1)  (reads still work)"

echo "== can a tenant clear the alarm?"
echo "   tenant-1 alarm disarm: $(as tenant-1 alarm disarm | head -1)"
echo "   alarms afterwards (root): [$(as root alarm list | tr '\n' ' ')]"
echo "   tenant-2 writes again:    $(as tenant-2 put /tenant-2/registry/after-disarm hello | head -1)"

echo "== recovery by an operator (root): delete the offender's data, compact, defrag, disarm"
T0=$(now)
as root del --prefix /tenant-1/fill/ | head -1
REV="$(as root endpoint status -w json | python3 -I -c 'import json,sys; print(json.load(sys.stdin)[0]["Status"]["header"]["revision"])')"
as root compact "$REV" | head -1
as root defrag --cluster | tr '\n' ' '; echo
as root alarm disarm | head -1
echo "   recovery took $(( $(now) - T0 )) s of operator commands"
status
echo "   tenant-2 writes:  $(as tenant-2 put /tenant-2/registry/after-recovery hello | head -1)"
echo "   tenant-3 writes:  $(as tenant-3 put /tenant-3/registry/after-recovery hello | head -1)"
