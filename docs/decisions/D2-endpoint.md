# D2: endpoint strategy - decision (2026-11-24)

**Decision: control planes can share one address through an SNI router with TLS passthrough. This
becomes a third `serviceType`, `SharedSNI`, and the recommended mode for density. `LoadBalancer`
(one address each) and `ClusterIP` remain.**

**Evidence** (`experiments/endpoint-sni-spike/README.md`, one run [M]): 20 names reachable through
one address with the client certificate verified end to end; unknown names refused; a failed backend
affects only its own name; about 13 ms added to connection establishment (p50 16.2 ms against 2.9 ms
direct) which is small against the datastore path's tens of milliseconds and paid once per long-lived
connection. The pool holds 11 addresses, so one address per control plane cannot give density here.

**Decision rule from the plan, applied.** All 20 names worked, a down backend did not disturb the
others, and the added latency is small: (b) adopted.

**What this obliges.**
- The endpoint host is a DNS name that resolves to the shared address: the first entry of
  `spec.network.dnsNames`, required for `SharedSNI`. Creating the DNS name is out of band (a wildcard
  record on the MikroTik, like the existing static DNS entries) and is recorded in the runbook.
- The route is a Traefik `IngressRouteTCP` with `tls.passthrough: true`, created by the endpoint stage
  and owned by the control plane. The router must never terminate TLS: the apiserver authenticates
  clients by certificate, so termination would break client authentication.
- The serving certificate must carry the endpoint host as a SAN (it already does: M3 adds the
  endpoint host and dnsNames).

**Caveats.** Single router replica, no failure test, no watch-throughput test, stand-in backends. The
router is a shared component: its failure takes down every control plane behind it, which conflicts
with the reliability principle unless it is run with several replicas; the endpoint stage does not
manage the router itself (operator-managed, like datastore pools).
