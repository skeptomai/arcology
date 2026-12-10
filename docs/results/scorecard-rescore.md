# M14: re-score of the comparison paper's scorecard (proposal for the owner)

Written 2026-12-02. The paper is `k3s-experiments/docs/hosted-control-plane-isolation.md`, section "Scorecard": 12 criteria, Kata against KubeVirt,
scores 1 to 5 (5 best for the operator), labels [S] source, [I] inferred, [M] measured. **The scores below are my proposal from the M11 to M14
evidence; the paper's owner decides.** Plain is not in the paper's scorecard (it is the baseline here), so it gets no score.

Evidence sources: `density-plain-kubevirt.md` (idle density, runs A to F), `light-load.md` (idle and light-load footprint, three runs each),
`scorecard-evidence.md` (the criterion-by-criterion collection), the M8 to M13 outcome notes, the A9 drill logs `hack/lab/results/drills-20261202-*.txt`,
`pool-sweep.md` (the pool measurement), and the code counts.

## Result

Two scores change. Six labels change from [I] to [M]. Under equal weights Kata still leads: **41 against 35** (was 42 against 34). The margin shrinks,
and two of the paper's sensitivity rows change.

| | Sub-criterion | Kata | KubeVirt | Was | Basis (new) |
|---|---|:-:|:-:|:-:|---|
| A1 | Per-control-plane overhead | 4 | 2 | 4 / 2 [I] | **[M]** idle 609 vs 854 MiB, under load 628 vs 918 MiB (1.5x), ready 16 vs 45 s; CPU about equal (67 vs 74 m idle, 220 vs 228 m loaded). Capacity: 25 per node (36 with a larger `/dev/shm`) vs 12 |
| A2 | Platform footprint | 4 | 2 | 4 / 2 [S] | unchanged [S] |
| B1 | What our controller must build | 4 | 2 | 4 / 2 [I] | **[M]** non-test Go: Kata 104 lines (a layer over Plain's 362), KubeVirt 757 plus guest agent 424, manifest 79, agent command 96, plus a guest-image pipeline |
| B2 | Guest OS lifecycle | 4 | 2 | 4 / 2 [I] | **[M]** KubeVirt needs a guest image per Kubernetes version with pinned checksums; Kata runs the upstream control-plane images by tag |
| B3 | Coupling to the runtime | 2 | 4 | 2 / 4 [S] | unchanged [S]; supported by the Kata findings (shim handler, pelagos#659, guest memory backed by a host tmpfs whose size caps capacity) |
| C1 | Failure blast radius | **2** | 4 | 3 / 4 [I] | **[M]** see below: Kata's failure at capacity is node-wide and takes already-running control planes down; KubeVirt stops at Pending |
| C2 | HA and self-healing | 4 | 3 | 4 / 3 [I] | **[M]** A9 drills: Kata kill recovery 2 to 6 s, 0 to 2 failed requests; KubeVirt eviction becomes a live evacuation, kill recovery 33 s, 0 failed requests |
| C3 | Upgrade and rollback safety | 3 | 3 | 3 / 3 [I] | unchanged; both pass the lifecycle suite within bounds. Speed differs (Kata pod roll about 15 s, KubeVirt 1.5 to 3 minutes per VM) but the criterion is safety |
| D1 | Visibility in standard tooling | 5 | 2 | 5 / 2 [S] | unchanged [S]; observed: the Kata tenant's three containers show by name, KubeVirt shows `virt-launcher` only |
| D2 | Silent-failure risk | 4 | **3** | 4 / 2 [I] | **[M]** KubeVirt V1: a silently stopped component was detected through readiness; not 3 to 4 because only the API server's `/readyz` is the VM's readiness |
| D3 | Diagnosing platform faults | 2 | 4 | 2 / 4 [I] | **[M]** Kata: #659 could be explained only from node-level, volatile evidence and needed purpose-built capture scripts; KubeVirt platform faults not exercised, so its 4 stays [I] |
| D4 | Mitigation toolbox | 3 | 4 | 3 / 4 [I] | unchanged; KubeVirt kill and evacuation measured, Kata pod and VMM recovery measured; no new information |
| | **A. Weight** | 8 | 4 | 8 / 4 | |
| | **B. Complexity** | 10 | 8 | 10 / 8 | |
| | **C. Reliability** | 9 | 10 | 10 / 10 | |
| | **D. Debugging** | 14 | 13 | 14 / 12 | |
| | **Total (equal weights)** | **41** | **35** | 42 / 34 | |

## The two changed scores

**C1 failure blast radius, Kata 3 to 2.** The paper scored Kata 3 expecting uniform guest artifacts and node-scoped, mostly start-time failures. What we
measured is worse than node-scoped start-time trouble: past a per-node number of microVMs the node does not just refuse new ones, **the control planes
already Ready fail too** (3 of 28 Ready after the next step in runs A and C, 0 of 28 in B, 36 and 25 clean then collapse in the one-at-a-time runs).
It reproduced in every sweep that went past 24 (seven of seven). The cause is understood and configurable (guest memory is a file in `/dev/shm`, and the
tmpfs fills; raising its size moved the collapse from 25 to 36), so the score reflects today's default behaviour and could rise with an admission cap
or a larger tmpfs. KubeVirt at its limit stops at Pending ("Insufficient memory"), 12 per node, with no collapse seen (never pushed past that point;
that is a gap). Separately, the Kata cold-start failure (pelagos#659) took a whole node's Kata control planes down for 2.5 hours after a boot.

**D2 silent-failure risk, KubeVirt 2 to 3.** The paper's worry was "wrapper alive, guest dead". Test V1 (M12) stopped a component silently and the
backend detected it through readiness. It is a 3, not a 4, because the VM's readiness is the API server's `/readyz`; a stopped controller manager or
scheduler is not what that probes, and the guest agent's own reports are on the serial console, not the API.

## Labels that change from [I] to [M] with the score unchanged

A1, B1, B2, C2 (and the two evidence rows for D2 and D3 above). The measurements agree with the paper's inference in each case, so the scores stand
and only their evidence changes. A1 deserves a caution: the paper's reason ("minimal guest vs full OS") predicted a big gap; the measured gap is
**1.5 times in memory, none in CPU under load, and 3 times in time to Ready**. The score difference (4 against 2) is larger than the measured
difference warrants on memory and CPU alone; it holds because Kata fits about twice as many control planes per node at the default settings and
starts three times faster. If the paper's owner wants the score to track memory alone, 4 against 3 would be defensible.

## Sensitivity, recomputed

| Weighting | Kata | KubeVirt | Leads | Was |
|---|:-:|:-:|---|---|
| Equal weights | 41 | 35 | Kata | 42 / 34 |
| Runtime coupling (B3) counts 3x | 45 | 43 | Kata | 46 / 42 |
| Runtime coupling (B3) counts 4x | 47 | 47 | **Tie** | 48 / 46 Kata |
| Runtime coupling (B3) counts 5x | 49 | 51 | **KubeVirt** | 50 / 50 tie |
| Ignore Weight (A) | 33 | 31 | Kata | 34 / 30 |
| Reliability and debugging only (C + D) | 23 | 23 | **Tie** | 24 / 22 Kata |
| Mitigation toolbox (D4) counts 5x | 53 | 51 | Kata | 54 / 50 |

Two things changed. KubeVirt now overtakes Kata when B3 counts **more than 4 times** a typical sub-criterion (the paper said 5), and the
reliability-and-debugging view is now a tie. The paper's reading still holds: the case that flips the result (a runtime that cannot host shim v2)
does not apply to a containerd target, and no other row flips it. The margin is thinner.

## What these measurements do not settle

- All footprint numbers are for one-replica, lightly loaded control planes on one node per backend; none is a many-tenant, heavy-load figure.
- KubeVirt was not pushed past 12 per node, so "no collapse" is "none seen up to the scheduler's limit".
- The paper's unscored factors (team familiarity, ecosystem, isolation strength, capabilities beyond the replaced system) are unchanged.
- The scores remain ordinal judgments; changing two of twelve on measurements is a proposal for reviewers, not a result.

## Addendum 2026-12-03: Kata C1 back to 3 after the design review

The C1 score of 2 above was for Kata's **default** configuration (see `docs/kata-design-review.md`). With the tmpfs sized, overhead declared and a slot cap
(`docs/results/kata-option-a.md`), 32 control planes ran clean and the 33rd was refused by the scheduler; with the cap set above what the tmpfs holds (48
slots) the loss returned at 38. Proposal: **Kata C1 = 3** (not 4: the cap depends on a measured 600 MB per microVM, the tmpfs is node-shared, pelagos#659 is separate).
Totals: Kata **42**, KubeVirt 35 (Reliability 10 / 10). Sensitivity: B3 3x 46 / 43, 4x 48 / 47 (Kata), 5x 50 / 51 (KubeVirt), so the crossover is 4.5 times;
ignore Weight 34 / 31; C + D only 24 / 23; D4 5x 54 / 51; with A1 at 4 / 3, totals 42 / 36 and crossover 4. KubeVirt has not had the same design review, so the comparison is still uneven.

## Addendum 2026-12-09: Kata C1 re-examined for the Pelagos 0.65.120 guard (stays 3)

Pelagos 0.65.120 (PR #667) refuses a Kata sandbox when the node's free `/dev/shm` is below the pod's memory limit (or 640 MiB) plus 256 MiB; the error names
pelagos#659. Measured on lab-node9 at the default 50% tmpfs (`hack/lab/results/kata-guard-0.65.120/`): 23 control planes Ready, the 24th refused, no SIGBUS, the running ones unaffected;
before the guard the same node ran 25 clean and the 26th collapsed (`docs/results/kata-run-g.md`: SIGBUS to QEMU). Kata also passed G15 three times in a row on 0.65.120.

**Result: Kata C1 stays 3. No score and no total changes (42 / 35, crossover 4.5 times).** What the guard changes: the "2 on the default configuration" no longer applies to
Pelagos 0.65.120 and later, because the default now ends in a refusal and not a collapse. What stops it earning a 4: (1) the guard checks free space when a sandbox is
created, so guests that touch more than the measured 600 MB after admission are not covered, and it was tested on one node with idle control planes; (2) the tmpfs is still shared
by everything on the node; (3) pelagos#659 (the cold-start loss, 2.5 hours on one node) is open. A 4 would need the guard shown to hold under heavy guest load and #659 closed.
One difference from the configured setup is expected to stay [I, not tested]: the guard runs on the node, so the refusal comes after the pod is placed there (a sandbox failure), while a declared overhead and slot cap
refuse in the scheduler, which can place the pod elsewhere.
