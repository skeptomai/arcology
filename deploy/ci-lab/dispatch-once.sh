#!/bin/sh
# One-shot dispatch of the acceptance workflow from lab-host (run by a transient systemd timer, see docs/acceptance/README.md). Reads a curl header file
# (Authorization: token ...) from $HDR, deletes it when done whether or not the dispatch worked, and sends Pushover on any failure.
# BACKEND_INPUT (default All) and RUNS_INPUT (default 3) choose the workflow inputs. TEST=1 sends a deliberately bad ref to learn whether the token may dispatch (404/422 = allowed, 401/403 = not) without starting a run.
set -u
HDR=/root/.arcology-dispatch-header; LOG=/var/log/arcology-acceptance-dispatch.log; URL=http://127.0.0.1:3030/api/v1/repos/skeptomai/arcology/actions/workflows/acceptance.yml/dispatches
push() { . /etc/cluster-scheduler/pushover.env; curl -s --max-time 20 --form-string "token=$PUSHOVER_API_TOKEN" --form-string "user=$PUSHOVER_USER_KEY" --form-string "title=$1" --form-string "message=$2" https://api.pushover.net/1/messages.json >/dev/null; }
say() { echo "$(date -Is) $*" >> "$LOG"; }
[ -n "${TEST:-}" ] || trap 'rm -f "$HDR"' EXIT
[ -r "$HDR" ] || { say "no header file"; push "Arcology acceptance NOT started" "dispatch header file missing on lab-host"; exit 1; }
if [ -z "${TEST:-}" ]; then
  pgrep -f '[a]cceptance-job.sh' >/dev/null && { say "a job is already running; not dispatching"; push "Arcology acceptance NOT started" "an acceptance job is already running"; exit 1; }
  crontab -l >/dev/null 2>&1 && say "note: lab-host crontab is active, so the 21:00 shutdown may be armed (the dispatch sets ignore_shutdown_guard)" 
  REF=main
else REF=no-such-ref-for-token-test; fi
code=$(curl -sS --max-time 30 -o /tmp/dispatch-resp.txt -w '%{http_code}' -X POST -H @"$HDR" -H 'Content-Type: application/json' \
  -d "{\"ref\":\"$REF\",\"inputs\":{\"backend\":\"${BACKEND_INPUT:-All}\",\"runs\":\"${RUNS_INPUT:-3}\",\"ignore_shutdown_guard\":\"true\"}}" "$URL" 2>>"$LOG")
say "dispatch ref=$REF http=$code $(head -c 300 /tmp/dispatch-resp.txt 2>/dev/null)"; rm -f /tmp/dispatch-resp.txt
[ -n "${TEST:-}" ] && { echo "http=$code"; exit 0; }
[ "$code" = 204 ] && { push "Arcology acceptance STARTED" "workflow dispatched (${BACKEND_INPUT:-All}, ${RUNS_INPUT:-3} run(s) each, shutdown guard off); watch Pushover for each run"; exit 0; }
push "Arcology acceptance NOT started" "dispatch returned HTTP $code; start it from the Forgejo Actions UI (see $LOG)"; exit 1
