#!/usr/bin/env bash
# Install the lab-suite runner on lab-host. Run from the workstation. STAGED: the owner runs this when the capability should go live.
# Refuses to install unless the cluster credentials are already in place on lab-host (README, "Credentials"); this script never
# creates or copies cluster credentials. Changes only: /srv/lab-storage/opt/arcology-ci-lab, /srv/lab-storage/arcology-ci-lab,
# a local image arcology-lab-runner, a repository-scoped runner with label "lab" in Forgejo, and arcology-lab-runner.service.
set -euo pipefail
NAZGUL="${NAZGUL:-root@lab-host.example.ts.net}"
FORGEJO_URL="${FORGEJO_URL:-http://lab-host.example.ts.net:3030}"
TOKEN_FILE="${FORGEJO_TOKEN_FILE:-${HOME}/.config/arcology/forgejo-token}"
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
OPT=/srv/lab-storage/opt/arcology-ci-lab
STATE=/srv/lab-storage/arcology-ci-lab
IMAGE=arcology-lab-runner:13.2.2-kubectl1.35.5-ctl1.14.4-prom3.5.4
REPO=skeptomai/arcology
r() { ssh -o BatchMode=yes "${NAZGUL}" "$@"; }
[[ -r "${TOKEN_FILE}" ]] || { echo "Cannot read ${TOKEN_FILE}" >&2; exit 1; }

echo "== 1/6 preflight (credentials must already exist)"
r 'pelagos ps | grep -q forgejo-forgejo' || { echo "The Forgejo container is not running on lab-host." >&2; exit 1; }
for f in kubeconfig id_ed25519 known_hosts; do
  r "[ -s ${STATE}/secrets/$f ]" || { echo "Missing ${STATE}/secrets/$f on lab-host. See deploy/ci-lab/README.md, Credentials." >&2; exit 1; }
done
r "stat -c '%a' ${STATE}/secrets/id_ed25519 ${STATE}/secrets/kubeconfig | grep -qv -E '^(600|400)\$' && { echo 'secrets must be mode 600 or 400' >&2; exit 1; } || true"
r 'systemctl is-active --quiet arcology-lab-runner.service' && { echo "already active; run uninstall.sh first" >&2; exit 1; } || true

echo "== 2/6 copy files"
r "mkdir -p ${OPT} ${STATE}/data ${STATE}/cache && chmod 700 ${STATE}/data"
scp -q "${HERE}/Remfile" "${HERE}/compose-arcology-lab-runner.reml" "${HERE}/runner-config.yml" "${HERE}/entrypoint.sh" "${HERE}/arcology-lab-runner.service" "${NAZGUL}:${OPT}/"
echo "== 3/6 build the image on lab-host"
r "cd ${OPT} && pelagos build --file Remfile --tag ${IMAGE} --network host ."
echo "== 4/6 registration token (fetched from the API and piped, never printed)"
if r "[ -f ${STATE}/data/.runner ]"; then echo "   already registered; keeping it"; else
  printf 'header = "Authorization: token %s"\n' "$(cat "${TOKEN_FILE}")" \
    | curl -fsS -K - "${FORGEJO_URL}/api/v1/repos/${REPO}/actions/runners/registration-token" \
    | python3 -I -c 'import json,sys; sys.stdout.write(json.load(sys.stdin)["token"])' \
    | r "umask 077; cat > ${STATE}/data/registration-token"
fi
echo "== 5/6 install and start"
r "cp ${OPT}/arcology-lab-runner.service /etc/systemd/system/ && systemctl daemon-reload && systemctl enable --now arcology-lab-runner.service"
echo "== 6/6 verify"
sleep 20
r "echo service: \$(systemctl is-active arcology-lab-runner.service); N=\$(pelagos ps | awk '/arcology-lab-runner/{print \$1; exit}'); [ -n \"\$N\" ] && pelagos logs \"\$N\" 2>&1 | tail -8"
echo "Next: trigger the workflow 'lab' from the Actions page (inputs: backend, runs). It never runs on push."
