#!/usr/bin/env bash
# Events to inject into the Postgres pool while it is under load (counterpart of events.sh).
#
# Usage: pg/events-pg.sh <maintenance | primary-kill | none>
#   maintenance   VACUUM (ANALYZE) every tenant database, the routine maintenance Postgres does
#   primary-kill  delete the Postgres pod. There is ONE instance, so this is a full outage until the
#                 StatefulSet recreates it; a replicated Postgres would fail over instead
#   none          do nothing (control run)
set -euo pipefail

NS=spike-pg
case "${1:?usage: pg/events-pg.sh <maintenance|primary-kill|none>}" in
  maintenance)
    echo "event: VACUUM ANALYZE every tenant database ($(date -u +%H:%M:%S)Z)"
    for db in $(kubectl -n "${NS}" exec postgres-0 -- psql -U postgres -tA -c "select datname from pg_database where datname like 'tenant\_%'"); do
      kubectl -n "${NS}" exec postgres-0 -- psql -U postgres -d "${db}" -q -c "vacuum (analyze)" >/dev/null
    done
    echo "event finished $(date -u +%H:%M:%S)Z"
    ;;
  primary-kill)
    echo "event: delete the Postgres pod, a single instance ($(date -u +%H:%M:%S)Z)"
    kubectl -n "${NS}" delete pod postgres-0 --wait=false
    ;;
  none) echo "event: none (control run)" ;;
  *) echo "unknown event: ${1}" >&2; exit 1 ;;
esac
