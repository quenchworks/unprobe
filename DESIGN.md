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

## Data: pods and events only

The first plan read each kubelet's `/metrics/probes` through the node proxy, as unevict does. It is not needed.
`prober_probe_total` would tell whether a container had ever passed its check, but the time of the kill says it too:
a check that never passed kills before `initialDelaySeconds + failureThreshold * periodSeconds`, and one passed check
moves the kill past that. So unprobe needs neither a node agent nor `nodes/proxy`, a right that reaches far beyond
metrics.

The kubelet sends an object 25 events and then one every five minutes, so a crash loop soon hides its own kills. The
operator therefore remembers a finding while the pod exists and its container goes on restarting.

## Causes

| Cause | How it is recognised | Opt-in fix |
|---|---|---|
| slow start | refused, at the first chance of that start, with no startupProbe; or the startupProbe gave up the same way | add a startupProbe with the liveness check and a longer allowance, or lengthen the one there is |
| slow answer | the failures say the check timed out | raise `timeoutSeconds` |
| failing | an error answer, or refused after it had answered | none: the probe may be right. Report only |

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

- kind e2e with five Deployments: each cause is named right, the opt-in fix stops the restarts of the two slow
  ones, the two broken ones are never changed, and one without the opt-in only gets a proposal.
- unit tests on the event messages above.
