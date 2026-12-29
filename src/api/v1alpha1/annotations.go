// Package v1alpha1 is the unprobe.quench-works.com/v1alpha1 API: the ProbeReport the operator keeps per
// workload and the annotations that steer it. charts/unprobe/crds holds the CustomResourceDefinition; keep the
// two in step.
package v1alpha1

// Group is the API group of every unprobe resource.
const Group = "unprobe.quench-works.com"

// WidenAnnotation set to "true" on a Deployment, StatefulSet or DaemonSet (or on its Namespace) opts it into
// having a probe that runs out of time given more. unprobe never makes a probe stricter, never removes one of
// yours, and never changes a readiness probe.
const WidenAnnotation = Group + "/widen"

// WidenedAnnotation is where the operator keeps the first value of everything it changed, as a JSON map of
// "<container>/<field>" to number, or to null for a startupProbe it added, so a restore can put it back.
const WidenedAnnotation = Group + "/widened"

// RestoreAnnotation set to "true" on a workload the operator changed puts the first values back and drops the
// opt-in, so the operator leaves it alone afterwards.
const RestoreAnnotation = Group + "/restore"

// ExcludeContainersAnnotation lists, comma separated, containers the operator reports on but never changes.
const ExcludeContainersAnnotation = Group + "/exclude-containers"

// KindLabel on a ProbeReport names the kind of workload it covers.
const KindLabel = Group + "/kind"
