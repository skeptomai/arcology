# Monitoring: how the controller's metrics reach the lab Prometheus and Grafana

**Path.** The controller exposes `/metrics` over HTTPS with authentication on port 8443. The replica that holds the leader lease labels its own pod
`arcology.skeptomai.com/leader=true` (`internal/observability/leaderlabel.go`). The Service `arcology-metrics-leader` (NodePort 30843, in
`config/prometheus/scrape/leader-service.yaml`) selects only that pod, so Prometheus always scrapes the leader, the only replica with real series. A Service over
both replicas would mix their counters into one series, and Pelagos does not honor `hostPort`, so per-pod scraping from outside is not possible.

**On lab-host** (`/srv/lab-storage/opt/home-monitoring/pelagos/config`, committed locally there, not pushed to GitHub):
- `prometheus/prometheus.yml`: job `arcology_controller` -> `198.51.100.55:30843` (any node IP works), bearer token from `prometheus/k3s-certs/arcology-metrics-token`
  (that directory is the mounted one; it is git-ignored).
- `prometheus/rules/arcology.yml`: a copy of `config/prometheus/rules/arcology.rules.yaml`. Reload: `curl -XPOST localhost:9090/-/reload` on lab-host.
- `grafana/provisioning/dashboards/arcology.json`: a copy of `config/grafana/arcology-dashboard.json` (Grafana re-reads provisioned dashboards every 30 s).

**The token** is the Secret `arcology-prometheus-token` (ServiceAccount `arcology-prometheus`, ClusterRole `arcology-metrics-reader`: GET /metrics only), created from
`config/prometheus/scrape/scrape-access.yaml`. To rotate: delete the Secret, apply the file again, copy the new token to lab-host.

**Alerts** go through the existing Alertmanager (Pushover), so a game day will notify the owner.

**Keeping the copies in sync.** The files in this repo are the source. After editing a rule or the dashboard: `make test-alerts`, copy to lab-host, reload.
