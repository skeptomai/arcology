#!/usr/bin/env bash
# Tear down E3: deletes only the arcology-capi-env namespace (the VM and its disk go with it).
set -euo pipefail
kubectl delete namespace arcology-capi-env --wait=true --timeout=300s
rm -f "$(cd "$(dirname "$0")" && pwd)/.kubeconfig"
