# Gate G15: result

Gate: three consecutive green acceptance runs per backend, each from a freshly installed controller, report committed, release tagged. **Met 2026-12-09.**

| Backend | Commit | Runs (UTC) | Result | Reports |
|---|---|---|---|---|
| Kata | `bf09255` | 2026-12-06 16:31, 19:07, 21:45 | 3 of 3 green, 15 criteria each | `bf09255/acceptance-Kata-run{1,2,3}-*.md` |
| KubeVirt | `bf09255` | 2026-12-06 18:00, 20:37, 23:15 | 3 of 3 green, 15 criteria each | `bf09255/acceptance-KubeVirt-run{1,2,3}-*.md` |
| Plain | `1984b8d` | 2026-12-08 17:11, 18:15, 19:19 | 3 of 3 green, 15 criteria each | `1984b8d/acceptance-Plain-run{1,2,3}-*.md` |
| Game day (A15, once per gate) | `979a042` | 2026-12-09 14:50 to 15:33 | 5 of 5 injections passed | `hack/lab/results/gameday-20261209-145022.txt` |

The per-run `STATUS-*.txt` files next to the reports carry the runner's own pass lines. The runs' `logs/` directories stay on lab-host under
`/srv/lab-storage/arcology-ci-lab/data/results/`.

## Game day (A15 alert evidence)

| # | Injection | Result |
|---|---|---|
| 1 | Kill the leading controller replica | the other replica took the lease in 17 s (bound 45 s) |
| 2 | Controller gone for 300 s | pass; `ArcologyNoLeader` fired |
| 3 | Kill a pool member and the pool leader | pass |
| 4 | Eviction and kill under two replicas | pass |
| 5 | Stalled control plane (two-minor version jump) | Stalled True in 3 s, the control plane kept serving, cleared in 3 s; `ArcologyControlPlaneStalled` fired |

It ran from the lab runner on lab-host (workflow `gameday`), with lab-host's Prometheus polled every 20 s for the alert evidence.

## Conditions and honest notes

- **Two commits.** Plain ran on `1984b8d`, Kata and KubeVirt on `bf09255`. Nothing between them touches code, only docs and committed result files, so the controller is the same.
- **Plain run attempt that does not count.** The first Plain dispatch on `1984b8d` (2026-12-08 14:01) failed before running any test: lab-node4's disk was full (93%, a `disk-pressure` taint), so the image build could not be scheduled and the manager did not become ready. That was lab housekeeping, not a controller fault. `pelagos system prune` on lab-node4 freed 365 GB, the stuck nested Cluster API VM was recreated, and the chain was dispatched again. All three counted Plain runs are from that second dispatch.
- **Kata needs `/dev/shm` headroom on lab-node9.** The Kata runs used `/dev/shm` remounted to 70% on lab-node9 (in memory only, a reboot restores 50%). With Pelagos 0.65.120 (PR #667) the admission guard refuses a Kata sandbox cleanly when free `/dev/shm` is too low (23 control planes admitted at 50%, the 24th refused, no SIGBUS). pelagos#659 stays open for the cold-boot case.
- **A13 (Cluster API) is Plain only** by decision, reported N/A on Kata and KubeVirt. **A14 is checked by the presence of the M14 result tables**, not re-measured.
- **Round 1 (2026-12-04 to 05, commit `d695025`) is not evidence.** It is recorded in `README.md` as invalid (faults in the test setup).
- **Known open items, not part of this gate:** cold-start nights (Kata failed night 1 on #659).
