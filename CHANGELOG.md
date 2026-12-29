# Changelog

What changed in each release, newest first. Versions are MAJOR.MINOR.YYYYMMDDNN; a minor can ship more
than once in a day. What comes next is in [ROADMAP.md](ROADMAP.md).

## 1.0 (2026-12-29)

- **`unprobe top`.** Containers killed by a liveness or startup probe, with the cause and what would help, from pods
  and events alone, with nothing installed.
- **Operator.** One Deployment that keeps a `ProbeReport` per workload and remembers a kill after its events are gone.
  No node agent, and no access to the kubelet.
- **Opt-in fix.** `unprobe.quench-works.com/widen=true` on a workload or its Namespace adds a startupProbe, or raises
  its wait or a `timeoutSeconds`, up to a cap. A probe that fails for another reason than time is never changed.
  `restore=true` puts the first values back.
- **Chart.** CRD, least-privilege RBAC (`operator.remediate=false` drops the patch rights) and a values schema.
