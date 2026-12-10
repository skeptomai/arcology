# Acceptance runs (M15, gate G15)

Gate: three consecutive green runs per backend, each from a freshly installed controller, report committed, release tagged. Reports are written here by `make acceptance`.

## Launch (no workstation needed)

1. Forgejo (`http://lab-host.example.ts.net:3030/skeptomai/arcology`) -> Actions -> workflow **acceptance** -> Run workflow -> choose `backend` (Plain, Kata, KubeVirt or All).
2. The lab runner on lab-host (`arcology-lab-runner.service`) takes it. Jobs: `build` (image for the commit, built on the cluster with Pelagos), then `<backend>-1`, `-2`, `-3` in a chain:
   the first red run stops that backend's chain. Each job is its own task (Forgejo's 3 hour limit each; one run is about 1 to 1.5 hours).
3. Each run: shutdown guard (refuses if the 21:00 power-off is closer than 110 minutes: defer it first), `hack/lab/preflight.sh`, delete and redeploy the
   manager (the CRDs stay: removing them would delete the long-lived `cs-*` tenants), `hack/lab/leakcheck.sh`, then `make acceptance` (`hack/acceptance.sh`).

## Monitor

- **Pushover** (owner's phone): `arcology-acceptance-monitor.timer` on lab-host (every 2 minutes, `deploy/ci-lab/acceptance-monitor.sh`) sends one message per run ending (PASS or FAIL with the criteria count)
  and one if a run makes no progress for 45 minutes. It reads the `STATUS` file each run writes; no Forgejo token involved.
- **Live progress:** the Actions page, or on lab-host `tail -f /srv/lab-storage/arcology-ci-lab/data/results/acceptance-<commit>/<backend>-run<N>/STATUS`.
- **Results:** `/srv/lab-storage/arcology-ci-lab/data/results/acceptance-<commit>/<backend>-run<N>/` (STATUS, preflight/deploy/leakcheck/acceptance logs, `acceptance/` report, `lab-results/`).
  Copy the reports into this directory and commit them when the gate is decided.

## Known blockers for a fully unattended gate

| Criterion | Problem | Needs |
|---|---|---|
| A13 (Cluster API) | **Resolved 2026-12-04.** The runner image has pinned `clusterctl` v1.14.4; the Plain job runs `hack/envs/capi/ensure.sh`, which creates (or reuses) the nested VM on lab-node8, installs Cluster API core and the manager at the run's image, and sets up the pool. Tested from the runner: environment ready in about 2 minutes, A13 17 of 17 | none; the VM `capi-host` in namespace `arcology-capi-env` stays between runs (`hack/envs/capi/down.sh` removes it) |
| A15 (alerts) | **Resolved 2026-12-04.** `promtool` 3.5.4 (pinned) is in the runner image; `make test-alerts` uses it locally. Tested from the runner: passes | none |
| A15 (game day) | `hack/lab/gameday.sh` (alerts actually fire) is not part of `make acceptance`. **Decision 2026-12-04: run once per gate**, not per run; the report cites that run (last full pass 2026-11-28) | run it once before tagging |
| Kata | runs on lab-node9 and collapses when `/dev/shm` fills (pelagos#659); the Pelagos agent may be working on lab-node9 | agree with the Pelagos agent before dispatching a Kata chain |

## Scheduled start from lab-host (one-shot)

`deploy/ci-lab/dispatch-once.sh` dispatches the workflow from lab-host without any session on the workstation. Arm it with a transient timer
(`systemd-run --unit=arcology-acceptance-dispatch --on-calendar="YYYY-MM-DD HH:MM:SS" sh .../dispatch-once.sh`) after placing a curl header file
`/root/.arcology-dispatch-header` (mode 600, `Authorization: token ...`); the script deletes that file when it finishes, sends Pushover on any failure,
and logs to `/var/log/arcology-acceptance-dispatch.log`. `TEST=1` checks the token with a bad ref without starting a run. Used on 2026-12-04 20:00 PST.

## Round 1 (2026-12-04 to 05): invalid, not evidence for G15

The first dispatch (commit d695025) ran run 1 on all three backends and every run failed. The failures were faults in the test setup, not in the controller,
and none of those runs counts toward the gate:

| Where | Fault | Fix |
|---|---|---|
| A13 (Plain) | The runner sets `KUBECONFIG` for the lab cluster; `capi.sh` only used the nested environment when it was unset, so A13 ran against the lab cluster and left a control plane behind | `capi.sh` always uses the nested environment (`CAPI_KUBECONFIG`) |
| A1/A4 (all) | S4 expected the shared pool to hold zero tenants; the long-lived `cs-*` tenants (and the A13 leftover) live there | S4 compares with the state at the start of the suite |
| A11 (all) | B1 ssh'd to lab-host; the runner has no key for it | B1 reads the backup through the backup store's HTTP API (LAN address from the runner) |
| A13 (Kata, KubeVirt) | Reported SKIPPED, which fails the gate, although A13 is Plain only by decision | Reported N/A |
| K3 (Kata) | `kata.sh` killed the first VMM on the node. Since the `cs-kata` tenant exists (2026-11-26) that is `cs-kata`'s, so the test tenant never lost Ready | The suite uses the VMM and shim that appeared with its own tenant (`kata-k3-diag.sh` shows the mechanism) |

Any `kata.sh` K3/K4 numbers from 2026-11-26 to 2026-12-05 are invalid; the earlier gate runs (2026-11-25) and the later one (`kata-20261205-082257.txt`, 13 of 13) are sound.
The raw round 1 results stay on the runner under `/data/results/acceptance-d695025/` with a note marking them invalid.
