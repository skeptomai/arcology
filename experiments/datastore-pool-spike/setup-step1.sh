#!/usr/bin/env bash
# Step 1 of the datastore pool spike: namespace + three-member shared etcd pool.
# CHANGES THE LIVE CLUSTER (new namespace spike-dspool on lab-node7-lab-node9 only). Undo with
# teardown.sh. Run from the workstation against the default kubeconfig context.
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
NS=spike-dspool
CERTS="$(mktemp -d)"
trap 'rm -rf "$CERTS"' EXIT

kubectl apply -f "$HERE/manifests/00-namespace.yaml"

bash "$HERE/gen-certs.sh" "$CERTS" "${TENANTS:-24}"
# Everything except the CA private key goes into one Secret. This is a throwaway spike,
# so the admin and tenant client certificates live beside the server certificate.
ARGS=()
for f in "$CERTS"/*.crt "$CERTS"/*.key; do
  [[ "$(basename "$f")" == "ca.key" ]] && continue
  ARGS+=(--from-file="$f")
done
kubectl -n "$NS" create secret generic etcd-pool-certs "${ARGS[@]}" --dry-run=client -o yaml | kubectl apply -f -

kubectl apply -f "$HERE/manifests/10-etcd-pool.yaml"
kubectl -n "$NS" rollout status statefulset/etcd --timeout=300s

ETCDCTL=(etcdctl --endpoints=https://localhost:2379 --cacert=/certs/ca.crt --cert=/certs/root.crt --key=/certs/root.key)
echo "== member list"
kubectl -n "$NS" exec etcd-0 -- "${ETCDCTL[@]}" member list -w table
echo "== cluster health"
kubectl -n "$NS" exec etcd-0 -- "${ETCDCTL[@]}" endpoint health --cluster -w table
