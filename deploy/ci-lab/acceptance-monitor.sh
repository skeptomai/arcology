#!/usr/bin/env bash
# Runs on lab-host (host, as root, from a systemd timer every 2 minutes). Watches the acceptance runs the lab runner writes under
# $RESULTS/acceptance-<commit>/<backend>-run<N>/STATUS and sends ONE Pushover message per event: a run ending (pass or fail, with the criteria line),
# or a run with no progress for $STALL_MIN minutes. Uses the scheduler's existing Pushover credentials; needs no Forgejo token. DRY_RUN=1 prints instead of sending.
set -uo pipefail
RESULTS="${RESULTS:-/srv/lab-storage/arcology-ci-lab/data/results}"; STALL_MIN="${STALL_MIN:-45}"
ENVF="${PUSHOVER_ENV:-/etc/cluster-scheduler/pushover.env}"; STATE="${STATE:-/var/lib/arcology-acceptance-monitor}"; mkdir -p "$STATE"
push() { # title message
  if [ -n "${DRY_RUN:-}" ]; then echo "PUSH [$1] $2"; return 0; fi
  . "$ENVF"; curl -s --max-time 20 --form-string "token=$PUSHOVER_API_TOKEN" --form-string "user=$PUSHOVER_USER_KEY" --form-string "title=$1" --form-string "message=$2" https://api.pushover.net/1/messages.json >/dev/null
}
for st in "$RESULTS"/acceptance-*/*/STATUS; do
  [ -f "$st" ] || continue
  d=$(dirname "$st"); id=$(basename "$(dirname "$d")")/$(basename "$d"); key="$STATE/$(echo "$id" | tr '/' '_')"
  last=$(tail -1 "$st")
  case "$last" in
    *" pass "*|*" fail "*)
      [ -f "$key.done" ] && continue
      verdict=$(echo "$last" | awk '{print toupper($2)}'); push "Arcology acceptance $verdict: $(basename "$d")" "${last#* }"; touch "$key.done" ;;
    *)
      [ -f "$key.stalled" ] && continue
      newest=$(find "$d" -type f -printf '%T@\n' 2>/dev/null | sort -n | tail -1); newest=${newest%.*}
      [ -z "$newest" ] && newest=$(stat -c %Y "$st")
      if [ $(( $(date +%s) - newest )) -gt $(( STALL_MIN * 60 )) ]; then
        push "Arcology acceptance STALLED: $(basename "$d")" "no progress for ${STALL_MIN}+ min; last status: ${last#* }"; touch "$key.stalled"
      fi ;;
  esac
done
