#!/usr/bin/env bash
# Remove everything the spike created. local-path volumes are reclaimed with the claims.
set -euo pipefail
kubectl delete namespace spike-dspool --ignore-not-found --wait=true
echo "Spike namespace removed."
