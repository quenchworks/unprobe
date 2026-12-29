# Roadmap

What comes next, in rough order. Each line is one change someone can pick up. Shipped changes are in
[CHANGELOG.md](CHANGELOG.md).

## Next

- **Metrics and alerts.** Prometheus metrics per workload and cause, a ServiceMonitor and a PrometheusRule, as unoom
  has.
- **Readiness report.** Pods that keep leaving their Service because a readiness check times out. Report only.
- **Measured throttling.** Say whether a slow check ran while the container was throttled, from unthrottle's report
  when both are installed.
- **CronJobs.** Widen the CronJob's job template, so the next run starts with it.
