#!/usr/bin/env bash
# Remove the D2 experiment and confirm the LoadBalancer address is free again.
set -euo pipefail
kubectl delete ns arcology-d2-test --wait=true
kubectl get svc -A | grep -c "198.51.100.249" || echo "address 198.51.100.249 is free"
