# Evidence for the comparison paper's scorecard, collected so far (M11 to M14)

The scorecard is in k3s-experiments `docs/hosted-control-plane-isolation.md` (section "Scorecard": 12 criteria, Kata 42, KubeVirt 34, scores 1 to 5, 5 best for the operator; labels [S] source, [I] inferred, [M] measured).
This file only collects evidence; **nothing has been re-scored** (M14 task 4 does that, after Kata is measured). "Candidate" means a measurement that could turn an [I] into an [M] or change the score; the paper's owner decides.
Plain is not in the scorecard (it compares Kata and KubeVirt); it is the baseline here.

> **Update 2026-12-02 (M14 finished):** this file is the evidence collection from before the last measurements. The light-load figures are in
> `light-load.md`, the pool sweep in `pool-sweep.md`, the Kata runs D to F in `density-plain-kubevirt.md`, and the proposed re-score in `scorecard-rescore.md`.
> Of the "Not yet measured" items at the end, the Kata sweep, the light-load run, the per-pool run (not its maximum) and the Kata A9 run are now done; the re-score
> and the decision-guide update are written (proposals, in the paper's working copy). Still not measured: heavy and many-tenant load, KubeVirt past its limit,
> a real node drain.

## Measured density numbers (lab-node8, idle control planes; details and limits in `density-plain-kubevirt.md`)

| | Plain | Kata | KubeVirt |
|---|---|---|---|
| Memory in use per control plane | about 270 MiB | about 606 MiB, swept to 24 on lab-node9 with the same method (kubelet working set); the M11 one-control-plane host RSS was about 662 MiB (shim 27 + QEMU 635) [M] | about 893 MiB |
| CPU in use per control plane (idle) | about 41 m | about 70-87 m (up to 24) [M] | about 83 m |
| Time to Available at the largest step | 15 to 20 s | not swept (cold-start night 1: 9025 s, pelagos#659) | 44 to 46 s |
| Control planes per node | 73 (CPU requests) | **about 24, then collapse** (pelagos#659 under load, not a requests limit); open | 12 (memory requests) |
| Requests per control plane | 135m CPU, 352Mi | pod limits 1Gi, 256Mi, 128Mi set by the backend (4 times the request, "an estimate until density measurements replace it") | about 202m CPU, 2072Mi (guest memory 1792Mi) |

Kata's guest sizing is derived from pod limits at 4 times the requests. The density sweep on Kata should therefore also settle whether that factor is right; it is an open M14 item.

## By criterion

| ID | Criterion (paper score Kata / KubeVirt, label) | Evidence so far | Status |
|---|---|---|---|
| A1 | Per-control-plane overhead (4 / 2, [I] "minimal guest vs full OS") | Memory in use, same method: Plain about 270 MiB, Kata about 606 MiB, KubeVirt about 893 MiB; CPU idle 41 m, about 70-87 m, 83 m; time to Available 15-20 s, 13-15 s, 44-46 s [M]. "KubeVirt costs more than Kata" holds, by about 1.5x on memory and about 3x on time to Available, a smaller memory gap than 4 vs 2 suggests | **Candidate [M]: measured for all three.** Re-score is the owner's call |
| A2 | Platform footprint (4 / 2, [S]) | Not touched by density. Both are already used elsewhere (paper note: no rescoring) | No change |
| B1 | What our controller must build (4 / 2, [I]) | Non-test Go lines: Plain 362, Kata 104 (a thin layer over Plain), KubeVirt 757, plus guest agent 424, guest manifest 79, guest-agent command 96, plus the guest-image pipeline [M, `wc -l`] | Supports the paper: Kata adds 104 lines on top of Plain; KubeVirt is 1356 lines of its own (757 + 424 + 79 + 96) plus the image pipeline, about 13 times as much. Candidate for [M] |
| B2 | Guest OS lifecycle (4 / 2, [I]) | KubeVirt needs a guest image per Kubernetes version (v1.34.1, v1.34.3, v1.35.5 exist in the registry) and a pinned-checksum image build; Kata uses stock upstream images [M, observed] | Supports the paper |
| B3 | Coupling to the runtime (2 / 4, [S]) | Kata needs a Pelagos shim v2 handler; the cold-start failure (pelagos#659) and the diag bundle are in that machinery | No change; the incident is consistent with it |
| C1 | Failure blast radius (3 / 4, [I]) | Kata: VMM and shim kill tests pass (39 of 39 checks, three runs, M11). Node-scoped Kata failure seen twice on lab-node9: after a cold boot (2.5 hours) and, reproducibly (4 of 4 sweeps that went past 24), when about 25 microVMs are created in steps of 4: pods that were already healthy failed too, and `cs-kata` went down each time; only lab-node9's Kata pods were affected [M] | Candidate: supports a node-wide, runtime-level blast radius for Kata |
| C2 | HA and self-healing (4 / 3, [I]) | A9 on two-replica tenants: Plain 0 failed requests, kill recovered in 4 s; KubeVirt an eviction becomes a VM evacuation, 1 failed request (1.0 s), kill recovered in 35 s [M]; Kata not in A9 (A10 pool-member kill: 0 failed requests on all three) | Partly measured; Kata A9 missing |
| C3 | Upgrade and rollback safety (3 / 3, [I]) | KubeVirt replaces VMs one at a time, 1.5 to 3 minutes per VM; Kata is a pod rollout, about 15 s [M, M8/M12 notes]; Secret propagation to a Kata pod 57 s [M, exp 36] | Candidate |
| D1 | Visibility in standard tooling (5 / 2, [S]) | `kubectl get pod` shows the Kata control plane's three containers by name; for KubeVirt it shows only `virt-launcher` with 13 sidecar and volume containers and not the control plane components [M, observed 2026-11-29] | Supports the paper |
| D2 | Silent-failure risk (4 / 2, [I]) | KubeVirt V1: a silently stopped component is detected through the readiness probe [M, M12]. Kata: per-component probes by design | Candidate for [M] on KubeVirt; the paper's worry did not materialise in the test |
| D3 | Diagnosing platform faults (2 / 4, [I]) | The Kata cold-start failure could only be explained from node-level evidence (shim and pelagos-cri logs, `/run/kata-containers`, `/run/pelagos-cri/shim/diag`), which is volatile; an unattended capture timer was needed [M, n=1]. Nothing equivalent for KubeVirt yet | Supports the paper for Kata (n=1) |
| D4 | Mitigation toolbox (3 / 4, [I]) | KubeVirt: VM kill recovery 35 s and evacuation on eviction measured; Kata: pod and VMM kill recovery measured in M11 | Not enough to change |

## Not yet measured (blocks G14 or the re-score)

- Kata density sweep (needs lab-node9; held for the 2026-11-30 cold-start evidence).
- A light-load run (the plan lists it) for all three; every number above is idle.
- Per-pool maximum (the shared etcd pool's own limit; `maxTenants` was raised for the sweeps but the pool was not pushed to failure).
- A Kata A9 drain/eviction run and a KubeVirt timing for the scorecard's C2/C3 under the same conditions.
- The re-score itself and the decision-guide update (M14 tasks 3 and 4).
