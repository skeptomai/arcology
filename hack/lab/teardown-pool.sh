#!/usr/bin/env bash
# Remove the lab etcd pool created by setup-pool.sh (the pool object, its credentials, and the etcd members and data).
set -euo pipefail
POOL="${1:-lab-pool}"
kubectl delete virtualizedcontrolplanedatastore "$POOL" --ignore-not-found
kubectl -n "${ARCOLOGY_NAMESPACE:-arcology-system}" delete secret "${POOL}-credentials" --ignore-not-found
kubectl delete ns "${POOL}-etcd" --ignore-not-found --wait=true
