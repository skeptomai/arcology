#!/usr/bin/env bash
# Install the Arcology CI runner on lab-host. Run from the workstation.
#
# What it changes on lab-host (and nothing else):
#   /srv/lab-storage/opt/arcology-ci/       the files in this directory
#   /srv/lab-storage/arcology-ci/           runner state and build caches
#   a local Pelagos image arcology-ci-runner    built from the Remfile
#   a repository-scoped runner registered in Forgejo (skeptomai/arcology only)
#   /etc/systemd/system/arcology-runner.service started and enabled
# It does not touch Forgejo's own service, the monitoring stack, or Docker.
#
# The registration token is fetched from the Forgejo API with the token in
# ~/.config/arcology/forgejo-token (sent to curl on stdin, never on a command line) and piped straight
# to lab-host; it is never printed. Undo with uninstall.sh.
set -euo pipefail

NAZGUL="${NAZGUL:-root@lab-host.example.ts.net}"
FORGEJO_URL="${FORGEJO_URL:-http://lab-host.example.ts.net:3030}"
TOKEN_FILE="${FORGEJO_TOKEN_FILE:-${HOME}/.config/arcology/forgejo-token}"
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
OPT=/srv/lab-storage/opt/arcology-ci
STATE=/srv/lab-storage/arcology-ci
IMAGE=arcology-ci-runner:13.2.2-go1.26
REPO=skeptomai/arcology

r() { ssh -o BatchMode=yes "${NAZGUL}" "$@"; }

[[ -r "${TOKEN_FILE}" ]] || { echo "Cannot read ${TOKEN_FILE}" >&2; exit 1; }

echo "== 1/6 preflight"
r 'pelagos ps | grep -q forgejo-forgejo' || { echo "The Forgejo container is not running on lab-host." >&2; exit 1; }
if r 'systemctl is-active --quiet arcology-runner.service'; then
  echo "arcology-runner.service is already active. Run uninstall.sh first to reinstall." >&2
  exit 1
fi

echo "== 2/6 copy files"
r "mkdir -p ${OPT} ${STATE}/data ${STATE}/cache && chmod 700 ${STATE}/data"
scp -q "${HERE}/Remfile" "${HERE}/compose-arcology-runner.reml" "${HERE}/runner-config.yml" \
       "${HERE}/entrypoint.sh" "${HERE}/arcology-runner.service" "${NAZGUL}:${OPT}/"

echo "== 3/6 build the runner image on lab-host (several minutes the first time)"
r "cd ${OPT} && pelagos build --file Remfile --tag ${IMAGE} --network host ."

echo "== 4/6 repository registration token (fetched from the API and piped, never printed)"
if r "[ -f ${STATE}/data/.runner ]"; then
  echo "   runner already registered (${STATE}/data/.runner exists); keeping it"
else
  printf 'header = "Authorization: token %s"\n' "$(cat "${TOKEN_FILE}")" \
    | curl -fsS -K - "${FORGEJO_URL}/api/v1/repos/${REPO}/actions/runners/registration-token" \
    | python3 -I -c 'import json,sys; sys.stdout.write(json.load(sys.stdin)["token"])' \
    | r "umask 077; cat > ${STATE}/data/registration-token"
  r "echo \"   token file: \$(wc -c < ${STATE}/data/registration-token) bytes\""
fi

echo "== 5/6 install and start the service (the container registers itself on first start)"
r "cp ${OPT}/arcology-runner.service /etc/systemd/system/arcology-runner.service && systemctl daemon-reload && systemctl enable --now arcology-runner.service"

echo "== 6/6 verify"
sleep 20
r "echo \"service: \$(systemctl is-active arcology-runner.service)\"; N=\$(pelagos ps | awk '/arcology-runner/{print \$1; exit}'); echo \"container: \${N:-none}\"; [ -n \"\${N}\" ] && pelagos logs \"\${N}\" 2>&1 | tail -12"
