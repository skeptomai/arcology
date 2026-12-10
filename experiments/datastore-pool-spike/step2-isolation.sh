#!/usr/bin/env bash
# Step 2 of the datastore pool spike: per-tenant isolation in a shared etcd pool.
# Changes only the spike pool (namespace spike-dspool). Safe to re-run: it resets nothing, so
# for a clean run use teardown.sh then setup-step1.sh first.
#
# Model under test: client certificate CN -> etcd user -> role limited to one key prefix.
set -uo pipefail
NS=spike-dspool
POD=etcd-0
BASE=(etcdctl --endpoints=https://localhost:2379 --cacert=/certs/ca.crt)
PASS=0; FAIL=0

as() { # as <identity> <etcdctl args...>; prints combined output, returns etcdctl's status
  local who="$1"; shift
  timeout 25 kubectl -n "$NS" exec "$POD" -- "${BASE[@]}" --cert="/certs/$who.crt" --key="/certs/$who.key" "$@" 2>&1
}
check() { # check <description> <expected: ok|denied> <identity> <etcdctl args...>
  local desc="$1" want="$2" who="$3"; shift 3
  local out rc
  out="$(as "$who" "$@")"; rc=$?
  local got="ok"
  if [[ $rc -ne 0 ]]; then
    if grep -qi "permission denied" <<<"$out"; then got="denied"; else got="error"; fi
  fi
  if [[ "$got" == "$want" ]]; then PASS=$((PASS+1)); tag="PASS"; else FAIL=$((FAIL+1)); tag="FAIL"; fi
  printf '%-4s %-62s expected=%-6s got=%-6s %s\n' "$tag" "$desc" "$want" "$got" "$([[ $got == error ]] && head -c 90 <<<"$out" | tr '\n' ' ')"
}

echo "== setup: users, roles, auth (as root, auth currently $(as root auth status 2>&1 | head -1))"
as root user add root --no-password >/dev/null 2>&1 || true
for i in 1 2 3; do
  as root user add "tenant-$i" --no-password >/dev/null 2>&1 || true
  as root role add "tenant-$i" >/dev/null 2>&1 || true
  as root role grant-permission "tenant-$i" --prefix=true readwrite "/tenant-$i/" >/dev/null 2>&1 || true
  as root user grant-role "tenant-$i" "tenant-$i" >/dev/null 2>&1 || true
done
as root auth enable
echo

echo "== within a tenant's own prefix"
check "tenant-1 writes its own key"                       ok     tenant-1 put /tenant-1/registry/a one
check "tenant-1 reads its own key"                        ok     tenant-1 get /tenant-1/registry/a
check "tenant-2 writes its own key"                       ok     tenant-2 put /tenant-2/registry/a two
echo "== across tenants"
check "tenant-1 writes tenant-2's key"                    denied tenant-1 put /tenant-2/registry/a hijack
check "tenant-1 reads tenant-2's key"                     denied tenant-1 get /tenant-2/registry/a
check "tenant-1 lists tenant-2's prefix"                  denied tenant-1 get --prefix /tenant-2/
check "tenant-1 reads the whole keyspace"                 denied tenant-1 get --prefix ""
check "tenant-1 watches tenant-2's prefix"                denied tenant-1 watch --prefix /tenant-2/ --rev=1
echo "== administration"
check "tenant-1 lists users"                              denied tenant-1 user list
check "tenant-1 disables authentication"                  denied tenant-1 auth disable
check "tenant-1 takes a whole-pool snapshot"              denied tenant-1 snapshot save /tmp/t1.db
check "tenant-1 defragments the pool"                     denied tenant-1 defrag
check "tenant-1 disarms pool alarms"                       denied tenant-1 alarm disarm
echo "== leases (etcd leases are not prefix-scoped; these probes show what is and is not protected)"
newlease() { as tenant-2 lease grant 600 2>&1 | awk '/granted/{print $2}'; }
LA="$(newlease)"; LB="$(newlease)"; LC="$(newlease)"
echo "tenant-2 granted leases: LA=$LA (holds a key), LB=$LB (empty), LC=$LC (holds a key)"
as tenant-2 put /tenant-2/registry/leased-a va --lease="$LA" >/dev/null
as tenant-2 put /tenant-2/registry/leased-c vc --lease="$LC" >/dev/null
echo "-- leases that hold another tenant's key"
check "tenant-1 lists all leases"                         denied tenant-1 lease list
check "tenant-1 reads TTL of tenant-2's keyed lease"      denied tenant-1 lease timetolive "$LA"
check "tenant-1 reads keys attached to tenant-2's lease"  denied tenant-1 lease timetolive "$LA" --keys
check "tenant-1 revokes tenant-2's keyed lease"           denied tenant-1 lease revoke "$LC"
echo "     leased key survived the revoke attempt: [$(as tenant-2 get /tenant-2/registry/leased-c --print-value-only 2>&1)]"
check "tenant-1 keeps tenant-2's keyed lease alive"       denied tenant-1 lease keep-alive --once "$LA"
echo "-- lease keep-alive impact: can tenant-1 extend the life of tenant-2's data?"
T0="$(as tenant-2 lease timetolive "$LA" 2>&1 | grep -o 'remaining([0-9]*s)')"
sleep 8
as tenant-1 lease keep-alive --once "$LA" >/dev/null 2>&1
T1="$(as tenant-2 lease timetolive "$LA" 2>&1 | grep -o 'remaining([0-9]*s)')"
echo "     tenant-2 sees its lease TTL before: $T0, 8 s later after tenant-1's keep-alive: $T1 (a higher value means it was extended)"
echo "-- an empty lease (nothing attached, so nothing to protect)"
check "tenant-1 revokes tenant-2's EMPTY lease (harmless)" ok     tenant-1 lease revoke "$LB"
echo
echo "== summary: $PASS as designed, $FAIL not as designed"
