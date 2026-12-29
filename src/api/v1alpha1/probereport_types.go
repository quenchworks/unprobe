package v1alpha1

import "k8s.io/apimachinery/pkg/runtime/schema"

var GroupVersion = schema.GroupVersion{Group: Group, Version: "v1alpha1"}

// ProbeReportResource is the plural resource the dynamic client addresses.
var ProbeReportResource = GroupVersion.WithResource("probereports")

// ProbeReportStatus is what the probes of one workload killed and what to do about it. A ProbeReport has no
// spec: the operator writes the status and nothing reads a desired state.
type ProbeReportStatus struct {
	Workload WorkloadRef `json:"workload"`
	// Updated is when this status last changed (RFC 3339).
	Updated string `json:"updated"`
	// Kills counts the containers the kubelet killed for a failed liveness or startup probe, from its events on
	// the pods that exist now. The kubelet limits how many events it sends, so it is a lower bound.
	Kills          int32  `json:"kills"`
	Recommendation string `json:"recommendation"`
	// Checks has one entry per container and probe that killed.
	Checks []Check `json:"checks,omitempty"`
	// LastAction is the operator's last change to the workload, if it made one.
	LastAction *Action `json:"lastAction,omitempty"`
	// ProposedPatch is the JSON patch the operator would apply if the workload carried widen=true; empty when
	// nothing would change or the workload has opted in.
	ProposedPatch string `json:"proposedPatch,omitempty"`
}

// WorkloadRef names the workload a report covers.
type WorkloadRef struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// Check is one probe that killed a container, summed across the workload's pods.
type Check struct {
	Container string `json:"container"`
	// Probe is liveness or startup.
	Probe string `json:"probe"`
	// Cause is a judge.Cause value.
	Cause string `json:"cause"`
	Kills int32  `json:"kills"`
	// Restarts is the containers' restart count, whatever restarted them.
	Restarts int32  `json:"restarts"`
	LastKill string `json:"lastKill"`
	// Message is the kubelet's last word on why the probe failed.
	Message string `json:"message,omitempty"`
}

// Action records a change the operator made.
type Action struct {
	Time    string `json:"time"`
	Message string `json:"message"`
}
