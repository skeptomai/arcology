#!/usr/bin/env bash
# Isolation probe for the Postgres pool (the counterpart of step2-isolation.sh for etcd).
#
# Each tenant has its own role and database, with access revoked from everyone else. The probe connects as
# tenant 1 and checks what it can and cannot do, and tries the per-role limit that etcd does not have.
# Needs at least tenants 1 and 2 (pg/tenants-pg.sh 2). Prints PASS or FAIL per expectation.
set -uo pipefail

NS=spike-pg
ADMIN_PW="$(kubectl -n "${NS}" get secret pg-admin -o jsonpath='{.data.password}' | base64 -d)"
pw() { printf '%s' "${ADMIN_PW}-tenant-$1" | sha256sum | cut -c1-24; }
PASS=0; FAIL=0

# as <tenant> <database> <sql>: run SQL as a tenant role over TCP (so password authentication applies)
as() { kubectl -n "${NS}" exec postgres-0 -- env PGPASSWORD="$(pw "$1")" psql -h 127.0.0.1 -U "tenant_$1" -d "$2" -tA -v ON_ERROR_STOP=1 -c "$3" 2>&1; }
check() { # check <description> <expect: ok|denied> <output-var-command...>
  local desc="$1" want="$2"; shift 2
  local out rc; out="$("$@")"; rc=$?
  local got=ok; [[ $rc -ne 0 ]] && got=denied
  if [[ "${got}" == "${want}" ]]; then PASS=$((PASS+1)); tag=PASS; else FAIL=$((FAIL+1)); tag=FAIL; fi
  printf '%-4s %-60s expected=%-6s got=%-6s %s\n' "${tag}" "${desc}" "${want}" "${got}" "$([[ ${got} == denied ]] && head -c 80 <<<"${out}" | tr '\n' ' ')"
}

echo "== own database"
check "tenant 1 connects to its own database"           ok     as 1 tenant_1 "select 1"
check "tenant 1 creates a table in its own database"    ok     as 1 tenant_1 "create table if not exists probe(x int)"
echo "== across tenants"
check "tenant 1 connects to tenant 2's database"        denied as 1 tenant_2 "select 1"
check "tenant 1 reads tenant 2's tables (via its own login)" denied as 1 tenant_2 "select count(*) from kine"
echo "== administration"
check "tenant 1 creates a role"                         denied as 1 tenant_1 "create role intruder login"
check "tenant 1 drops tenant 2's database"              denied as 1 postgres "drop database tenant_2"
check "tenant 1 connects to the postgres admin database" denied as 1 postgres "select 1"
echo "== what a tenant can learn"
echo "   databases visible to tenant 1 (metadata): $(as 1 tenant_1 "select string_agg(datname, ',') from pg_database where datname like 'tenant\_%'" | head -c 120)"

echo "== per-role limit (a feature etcd does not have)"
kubectl -n "${NS}" exec postgres-0 -- psql -U postgres -q -c "alter role tenant_1 connection limit 1" >/dev/null
# hold one connection open, try a second
kubectl -n "${NS}" exec postgres-0 -- sh -c "PGPASSWORD='$(pw 1)' psql -h 127.0.0.1 -U tenant_1 -d tenant_1 -c 'select pg_sleep(6)' >/dev/null 2>&1 &" >/dev/null
sleep 2
check "a second connection beyond the role's limit of 1" denied as 1 tenant_1 "select 1"
sleep 5
kubectl -n "${NS}" exec postgres-0 -- psql -U postgres -q -c "alter role tenant_1 connection limit -1" >/dev/null
echo "== per-tenant size is visible"
kubectl -n "${NS}" exec postgres-0 -- psql -U postgres -tA -c "select datname || ': ' || pg_size_pretty(pg_database_size(datname)) from pg_database where datname like 'tenant\_%' order by 1 limit 4" | sed 's/^/   /'
echo
echo "== summary: ${PASS} as hoped, ${FAIL} not as hoped"
