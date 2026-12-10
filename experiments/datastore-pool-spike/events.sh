#!/usr/bin/env bash
# Events to inject into the shared etcd pool while it is under load. Used by with-event.sh.
#
# Usage: events.sh <maintenance | follower-kill | leader-kill | none>
#   maintenance    compact all history, then defragment every member (what a pool controller must do
#                  regularly, because the tenant apiservers' own compaction is disabled)
#   follower-kill  delete the pod of one non-leader member (the StatefulSet recreates it)
#   leader-kill    delete the pod of the current leader
#   none           do nothing (control run)
set -euo pipefail

NS=spike-dspool
BASE=(etcdctl --endpoints=https://localhost:2379 --cacert=/certs/ca.crt --cert=/certs/root.crt --key=/certs/root.key)
ETCD() { kubectl -n "${NS}" exec "${1}" -- "${BASE[@]}" "${@:2}" 2>&1 | grep -v '"level":"warn"'; }

status_json() { kubectl -n "${NS}" exec etcd-0 -- "${BASE[@]}" endpoint status --cluster -w json 2>/dev/null; }
leader_pod() {
  status_json | python3 -I -c '
import json, sys
for e in json.load(sys.stdin):
    s = e["Status"]
    if s["leader"] == s["header"]["member_id"]:
        print(e["Endpoint"].split("//")[1].split(".")[0])'
}
follower_pod() {
  status_json | python3 -I -c '
import json, sys
for e in json.load(sys.stdin):
    s = e["Status"]
    if s["leader"] != s["header"]["member_id"]:
        print(e["Endpoint"].split("//")[1].split(".")[0]); break'
}
revision() { status_json | python3 -I -c 'import json,sys; print(json.load(sys.stdin)[0]["Status"]["header"]["revision"])'; }

case "${1:?usage: events.sh <maintenance|follower-kill|leader-kill|none>}" in
  maintenance)
    REV="$(revision)"
    echo "event: compact to revision ${REV}, then defragment all members ($(date -u +%H:%M:%S)Z)"
    ETCD etcd-0 compact "${REV}" | head -1
    ETCD etcd-0 defrag --cluster | tr '\n' ' '; echo
    echo "event finished $(date -u +%H:%M:%S)Z"
    ;;
  follower-kill)
    POD="$(follower_pod)"
    echo "event: delete follower ${POD} ($(date -u +%H:%M:%S)Z)"
    kubectl -n "${NS}" delete pod "${POD}" --wait=false
    ;;
  leader-kill)
    POD="$(leader_pod)"
    echo "event: delete LEADER ${POD} ($(date -u +%H:%M:%S)Z)"
    kubectl -n "${NS}" delete pod "${POD}" --wait=false
    ;;
  none)
    echo "event: none (control run)"
    ;;
  *)
    echo "unknown event: ${1}" >&2
    exit 1
    ;;
esac
