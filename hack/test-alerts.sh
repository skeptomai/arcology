#!/usr/bin/env bash
# Run promtool (check rules, unit-test rules) from the prom/prometheus image with Pelagos on lab-host, so nothing is installed on the
# workstation. If a local promtool exists it is used instead. Usage: hack/test-alerts.sh
set -euo pipefail
cd "$(dirname "$0")/.."; D=config/prometheus/rules
if command -v promtool >/dev/null; then
  promtool check rules $D/arcology.rules.yaml && promtool test rules $D/arcology.rules.test.yaml; exit
fi
HOST="${ALERT_TEST_HOST:-root@lab-host.example.ts.net}"; T=$(ssh "$HOST" mktemp -d)
trap 'ssh "$HOST" "rm -rf $T"' EXIT
tar -C $D -cf - arcology.rules.yaml arcology.rules.test.yaml | ssh "$HOST" "tar -C $T -xf - && chmod -R a+rX $T"
ssh "$HOST" "pelagos run --rm --network none --bind-ro $T:/rules prom/prometheus:latest /bin/promtool check rules /rules/arcology.rules.yaml && pelagos run --rm --network none --bind-ro $T:/rules prom/prometheus:latest /bin/promtool test rules /rules/arcology.rules.test.yaml"
