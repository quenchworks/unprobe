# unprobe: design

unprobe finds containers that Kubernetes restarts because of their liveness probe, says why the probe
failed, and, where you opt in, widens the probe. It is the probe sibling of unthrottle (CPU), unoom
(memory) and unevict (disk).

## What Kubernetes shows (kind, v1.37.0, 2026-12-29)

A lab with three Deployments: one that starts answering after 40 s, one whose check takes 2 s against
`timeoutSeconds: 1`, one that is healthy.

| Source | What it gives |
|---|---|
| Event `Killing` on the pod | `Container app failed liveness probe, will be restarted`, with a count. The proof that the probe caused the restart. |
| Event `Unhealthy` on the pod | `Liveness probe failed: ` and the reason: `... timed out after 1s`, or `connect: connection refused`. `fieldPath` names the container. |
| kubelet `/metrics/probes` | `prober_probe_total` per container, probe type and result. |
| same | `prober_probe_duration_seconds`, a histogram. It had no series for the two containers whose probe never succeeded, so it cannot tell how slow a failing check is. |
| pod status | `restartCount`, and a last state of exit code 137 with reason `Error`. Nothing in it names the probe. |

So `kubectl get pod` shows a crash, and only the events, kept for an hour by default, name the probe.

## Data, with no DaemonSet

As in unevict: one operator reads events, pods, and each kubelet through the API server's node proxy
(`/metrics/probes`, and `/metrics/cadvisor` for CPU throttling). No node agent, no host mounts.

## Causes

| Cause | How it is recognised | Opt-in fix |
|---|---|---|
| slow start | killed before the first liveness success of that start, with no startupProbe | add a startupProbe with the liveness check and a longer allowance |
| slow answer | the failures say the check timed out | raise `timeoutSeconds` |
| slow answer under CPU throttling | the same, and the container was throttled in the window | raise `timeoutSeconds`, and name the CPU limit (unthrottle's subject) |
| failing | an HTTP status, or refused after it had answered | none: the probe may be right. Report only |

The last row is the important one. A liveness probe that restarts a broken container is doing its job, so
unprobe never touches a probe whose failures are not about time.

## Opt-in remediation

`unprobe.quench-works.com/widen: "true"` on a Deployment, StatefulSet or DaemonSet, or on its Namespace.
Each change is a JSON patch that first tests the values it read. The first values go into
`unprobe.quench-works.com/widened`, and `restore: "true"` puts them back. unprobe never removes a probe,
never makes one stricter, and never changes a readiness probe.

## Out of scope for 1.0

- Readiness probes: they take a pod out of a Service, they do not restart it. Reported later.
- Bare Pods and Jobs: probes cannot be changed on a running pod. Report only.

## Checks before 1.0

- kind e2e with the three Deployments above plus one that answers 500 after a while: each cause is named
  right, the opt-in fix stops the restarts of the first two, and the last one is never changed.
- unit tests on the event messages above.
