# M11 gate runs on Kata (run from the lab-host lab runner)

Backend Kata on the canary node lab-node9, Pelagos 0.65.114, manager image 2b7ef65. Orchestration ran on lab-host (Forgejo workflow `lab`), not on the workstation.

| Suite | Runs | Result | Log |
|---|---|---|---|
| e2e | 3 | 61 passed, 0 failed | `e2e-Kata-20261125-192544.txt` |
| lifecycle | 3 | 66 passed, 0 failed | `lifecycle-20261125-193129.txt` |
| kwok | 3 | 36 passed, 0 failed | `kwok-20261125-203946.txt` |
| real worker (A3) and sonobuoy quick (A2) | 3 | 42 passed, 0 failed | `worker-20261125-204319.txt` |
| failure injection | 3 | 51 passed, 0 failed (rerun after fixing the harness) | `failure-20261125-213442.txt` |
| Kata checks K1, K2, K4 | 3 | pass | `kata-20261125-211714.txt` |
| Kata check K3 on 0.65.114 (kill the VMM, pod recovers) | 3 | **failed** every run: Ready dropped after 8-11 s and never recovered (pelagos#642) | `kata-20261125-211714.txt` |
| Kata checks on **0.65.115**, VMM kill | 3 | 39 passed, 0 failed: Ready drops in 1-2 s, recovers in 7-15 s, a new VMM each run | `kata-20261125-220220.txt` |
| Kata checks on **0.65.115**, shim kill (`KILL=shim`) | 3 | 39 passed, 0 failed: Ready drops in 6-7 s, recovers in 17-21 s, shim replaced, no orphans | `kata-20261125-221231.txt` |

On 0.65.114, K3 failed because of pelagos#642 (the sandbox stayed SANDBOX_READY after the VMM died, so the kubelet never replaced it) and `KILL=shim` hit pelagos#641. Both are fixed in Pelagos 0.65.115 (PR #643), validated here, and accepted. The suites above other than the last two ran on 0.65.114; they were not repeated on 0.65.115.

Notes on the runs, so the numbers are read correctly:
- An earlier failure-suite run completed only once inside the first gate (17 checks) because `failure.sh` ignored `RUNS`; fixed in e07c9ec. A second attempt failed its run 2 at "baseline: Ready" because the previous run's namespace was still terminating; fixed in a774d1d (the suites now wait for namespace deletion). The third attempt is the one in the table.
- The first Kata-checks run in the first gate (`kata-20261125-205656.txt`) failed K1 and K3 for a harness reason: the runner's ssh key was not found through `$HOME`. Fixed in 1d4bc49; the table row is the later run.
- Material propagation into a Kata guest: 63-89 s in these runs (experiment 36: 57 s); the same update reached a native pod on the same node in 2-61 s. Footprint of one control plane on the host: shim about 27 MiB plus QEMU about 630 MiB.
- An earlier lifecycle run driven from the workstation logged a 1818 s rotation time because the laptop was suspended; it is not a product measurement (the prober shows the rotation at about 109 s). Those the workstation logs are not part of this table.
