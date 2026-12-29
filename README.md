# unprobe

**English** · [العربية](README.ar.md) · [Español](README.es.md)

unprobe finds Kubernetes containers that their own liveness probe keeps restarting, says why the probe failed, and, where you opt in, gives the probe more time.

A liveness probe that is too strict restarts a healthy container. `kubectl get pod` then shows a crash loop with exit code 137 and reason `Error`, which looks like a memory kill or a bug. Only the kubelet's events name the probe, and the API server drops them after an hour. unprobe reads those events, joins them with the pods they are about, and tells a probe that ran out of time from a probe that is right.

It is the probe sibling of [unthrottle](https://github.com/quenchworks/unthrottle) (CPU), [unoom](https://github.com/quenchworks/unoom) (memory) and [unevict](https://github.com/quenchworks/unevict) (disk), and part of the [QuenchWorks](https://quench-works.com) tools.

## Causes

| Cause | How it is recognised | Opt-in fix |
|---|---|---|
| `slow start` | Nothing listened yet, and the container was killed at the probe's first chance; or its startup probe gave up the same way | Add a `startupProbe` with the same check, or let the existing one wait three times as long |
| `slow answer` | The check itself ran out of time | Raise `timeoutSeconds` three times |
| `failing` | An error answer, or a container that answered before and then stopped | None. The probe may well be right |
| `unknown` | The events do not say yet | None |

The third row matters most. A liveness probe that restarts a broken container does its job, so unprobe never changes a probe whose failures are not about time. When a slow check belongs to a container with a CPU limit, the advice names the limit, since throttling makes a check slow too.

## Try it

`unprobe top` needs nothing installed in the cluster, only the right to list pods and events:

```bash
go install github.com/quenchworks/unprobe/src/cmd/unprobe@latest
unprobe top
```

```
NAMESPACE    POD                          CONTAINER  PROBE     KILLS  LAST  CAUSE        ADVICE
unprobe-e2e  slow-answer-d8d867699-chj6n  app        liveness  3      4s    slow answer  raise livenessProbe.timeoutSeconds to 3
unprobe-e2e  slow-start-5d87689bdb-bw8gs  app        liveness  3      5s    slow start   add a startupProbe that waits up to 1m0s
unprobe-e2e  watcher-7865cd8dd5-qhsv5     app        liveness  3      9s    slow answer  raise livenessProbe.timeoutSeconds to 3
unprobe-e2e  broken-d4d98d9b9-qz2fp       app        liveness  1      10s   failing      not a matter of time: read the container's log
unprobe-e2e  stopped-85778bbbb5-j65np     app        liveness  1      10s   failing      not a matter of time: read the container's log
```

The operator keeps one `ProbeReport` per workload and remembers a kill after its events are gone:

```bash
helm install unprobe oci://ghcr.io/quenchworks/charts/unprobe -n unprobe-system --create-namespace
kubectl get probereports -A
```

## Giving a probe more time

Nothing changes until a workload opts in:

```bash
kubectl annotate deploy/api unprobe.quench-works.com/widen=true
# later, to put the first values back and leave the workload alone:
kubectl annotate deploy/api unprobe.quench-works.com/restore=true
```

The operator patches the pod template of a Deployment, StatefulSet or DaemonSet, which restarts its pods once. An added `startupProbe` runs the same check as the liveness probe and waits three times as long, at least a minute; once it passes, the liveness probe takes over unchanged. `timeoutSeconds` goes up three times per step, to 30 seconds at most, and a startup wait to 10 minutes at most. If a container is still silent at the longest wait, the advice is to check the port and path.

Each write follows a test of the value that was read, so a probe that somebody changed in the meantime fails the patch instead of being overwritten. The first values go into `unprobe.quench-works.com/widened`. A pod from before a change never causes another one.

Annotating a Namespace opts in every workload there that does not set the key itself; `widen: "false"` on a workload opts it out. `unprobe.quench-works.com/exclude-containers: istio-proxy` keeps a sidecar out. Without the opt-in, each report carries `proposedPatch`, the JSON patch the operator would apply. A bare Pod or a Job is reported only.

unprobe never makes a probe stricter, never removes one of yours, and never changes a readiness probe.

If a tool such as Argo CD or Flux owns the workload, put the change into its source as well, or it will be reverted there.

## What it can miss

- The kubelet sends few events about a container that restarts all the time, so `KILLS` is a lower bound.
- `unprobe top` sees only what the events still hold, one hour by default.
- Readiness probes are out of scope: they take a pod out of a Service and restart nothing.

## Rights

One Deployment, with no node agent, no host mounts and no access to the kubelet. It lists pods and events, reads the owners of pods and their namespaces, writes its own ProbeReports and events, and, with `operator.remediate`, lists and patches Deployments, StatefulSets and DaemonSets.

## Chart values

| Value | Default | Meaning |
|---|---|---|
| `operator.interval` | `30s` | How often pods and events are read |
| `operator.keep` | `1h` | How long a kill counts after it happened |
| `operator.maxTimeout` | `30s` | Largest `timeoutSeconds` to suggest or set |
| `operator.maxStartup` | `10m` | Longest a `startupProbe` may wait |
| `operator.remediate` | `true` | Grant patch rights for the opt-in fix; `false` reports and proposes only |

## Develop

```bash
make help        # every target
make check       # gofmt, vet, tests, CVE scan, chart lint
make e2e         # kind: five apps, their causes, the fix, restore
make kind-down
```

[DESIGN.md](DESIGN.md) records the kubelet behaviour unprobe is built on, seen on Kubernetes v1.37.0.

## License

[MIT](LICENSE)
