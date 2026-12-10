# Lab test set

> **Placeholders.** The hostnames and addresses in this harness are placeholders for the author's lab: `lab-host` (the build and CI machine), `lab-node4` to
> `lab-node9` (the cluster nodes), `192.0.2.0/24` and `198.51.100.0/24` (documentation address ranges). Replace them with your own before running anything here.

Everything here runs against the real lab cluster (lab-node4-9, Pelagos), not envtest. The fast tests (L0 to L2, `make test`, `make lint`) need no
cluster and are what CI runs on every push (see "CI" below). The suites in this directory are the L5 and L6 tests the plan calls gates.
Nothing here uses lab-node7, which belongs to another project.

## Quick start

```
make lab-preflight BACKEND=Kata          # is the lab ready? (nodes, manager, pool, RuntimeClass, orphans, stale port-forwards)
make test-lab-all BACKEND=Kata RUNS=3    # a milestone gate: every suite, three runs each, one summary (omit RUNS for one run)
```

A milestone exit gate passes when every suite passes **three runs in a row** (`RUNS=3`). Routine checks are a single run, which is the default. Each run creates its own tenant and removes it afterwards.

## Prerequisites (once per lab)

| What | How |
|---|---|
| Manager deployed | `make image` (builds on the cluster with Pelagos, never Docker) then `make deploy IMG=192.0.2.2:5004/arcology/manager:<sha>`; the commit must be pushed to `forgejo` first |
| etcd pool `lab-pool` | `hack/lab/setup-pool.sh` (`teardown-pool.sh` removes it) |
| Kata node (Kata runs only) | `make kata-node NODE=lab-node9` (`hack/envs/kata-node/install.sh`; reverse with `remove.sh`). Pelagos >= 0.65.114, `/dev/kvm`, x86_64 |
| `sonobuoy` (worker suite) | v0.57.5, SHA-256 checked; owner-approved install |
| Long runs | the lab powers off at 21:00 (America/Los_Angeles); defer it first |

Tenants are pinned by `backend.sh`: Plain to `node-class: performance` (lab-node4-6), Kata to `KATA_NODE` (default lab-node9, where the `kata` RuntimeClass is pinned too).

## The suites

Variables: `BACKEND=Plain|Kata` (default Plain), `RUNS` (default 1; use 3 for a gate). Logs go to `hack/lab/results/<suite>-<timestamp>.txt` and are committed with the milestone.

| Script | Make target | What it proves | Checks per run | About |
|---|---|---|---|---|
| `e2e.sh` | `make test-lab` | S1-S4: tenant Ready, kubectl works, isolation between two tenants, datastore binding and delete | 21 | 3 min |
| `lifecycle.sh` | `test-lab-lifecycle` | A5 scale 1-3-2, A6 patch and minor upgrade, two-minor jump refused, bad image stalls and recovers, A7 certificate rotation, A12 Retain/Delete. Each with a request prober: failed requests and longest outage within bounds | 22 | 15-20 min |
| `failure.sh` | `test-lab-failure` | M7 failure injection: break datastore credentials, the workload, the endpoint; status turns unhealthy with a specific reason, never Ready=True while broken, recovers | 17 | 8 min |
| `kwok.sh` | `test-lab-kwok` | 50 simulated nodes Ready, 200 pods Running, TokenRequest, RBAC (KWOK from its container image) | 12 | 3 min |
| `worker.sh all` | `test-lab-worker` | A3: a KubeVirt VM worker joins with the M7 token, Ready, pod, exec, logs, DNS. A2: sonobuoy quick conformance | 14 | 12 min |
| `kata.sh` | `test-lab-kata` | Kata only. K1 proof of virtualization (qemu holds /dev/kvm, apiserver not in the host process table, guest kernel differs), K2 Secret propagation into the guest next to a native pod, K3 VMM kill and recovery, K4 footprint | 13 | 5 min |
| `capi.sh` | n/a | A13: a Cluster API `Cluster` uses a `VirtualizedControlPlane`. Needs the nested Cluster API environment (`hack/envs/capi/up.sh`). Plain only; skipped on Kata by decision (core-controller code, shared by both backends) | 17 | 20 min with setup |
| `run-all.sh` | `test-lab-all` | Runs the suites above for one backend N times and prints one summary (`results/gate-<backend>-<ts>.txt`) | n/a | about 1 h per run of everything |

Outcome records with the numbers are in `docs/outcomes/` (M8 lifecycle, M9 capi, M10 workers and conformance, M11 Kata).

## Run length: Forgejo ends any task after 3 hours

The lab workflow cannot run longer than three hours: Forgejo's default `ENDLESS_TASK_TIMEOUT` (nothing under `[actions]` in lab-host's app.ini
changes it) marks a task failed at 3h, whatever `timeout-minutes` or the runner say. A three-run KubeVirt gate takes about four hours, so
dispatch it in parts (for example lifecycle on its own, then the other suites). Results are copied to `/data/results/` on the runner after every
suite, so a killed run keeps what it finished.

## After a run

- **Pelagos gaps:** pelagos#641 (killing the Kata shim orphans the VM) and #642 (when the VMM dies the sandbox stays ready) are **fixed** (#642 validated on 0.65.115, 3 of 3, `kata-20261125-220220.txt`), so K3 is expected to pass; `KILL=shim hack/lab/kata.sh` exercises #641 and can leave a qemu to clean up. Open: pelagos#659 (all Kata pods on a node fail together when `/dev/shm` fills; SIGBUS to qemu, see `docs/results/kata-run-g.md`).
- **Orphans:** after any shim or VMM kill, on the Kata node remove orphan `qemu-system`/`virtiofsd` processes (`ps -eo ppid,args | grep qemu`, PPID 1) and stale `/run/kata/<sandbox>` directories. `preflight.sh` reports them.
- **Stale port-forwards** make the next run fail with "tenant reachable": `run-all.sh` kills them; otherwise kill the `kubectl port-forward` by hand. Do not use `pkill -f` with a pattern that also appears in your own command line.
- **Pelagos' own shim e2e** (`scripts/test-shim-runtimeclass-e2e.sh`) deletes the generic `kata` RuntimeClass when it ends; the lab uses its own `arcology-kata` class (handler kata), which it does not touch.
- **Residue:** `hack/list-residue.sh` and `hack/sweep-e2e.sh` list and remove leftover lab objects (only `lab-*` and `arcology-*` namespaces are ever ours).

## CI

- `.forgejo/workflows/ci.yml` runs `make ci` (lint plus L0 to L2) on every push and pull request, on the push runner on lab-host.
- `.forgejo/workflows/lab.yml` runs these lab suites in CI, **staged and off**: manual dispatch only (inputs backend, runs, suites, deploy), taken only by a
  runner with the label `lab` that does not exist yet (`deploy/ci-lab/`, files only, credentials not provided). No schedule. See
  `docs/decisions/D9-lab-ci.md` for what is decided and what is left to the owner. Today the suites are run by hand with `make test-lab-all`.
