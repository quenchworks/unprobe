// Package judge reads the kubelet's events on a pod and says which probe killed a container and whether time
// was the reason. It needs nothing but pods and events: no node agent and no access to the kubelet.
package judge

import (
	"regexp"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
)

// Cause is why a probe killed a container.
type Cause string

const (
	// SlowStart: nothing listened yet when the probe gave up, on a start that had not passed it once.
	SlowStart Cause = "slow start"
	// SlowAnswer: the check itself ran out of time.
	SlowAnswer Cause = "slow answer"
	// Failing: an error answer, or a container that stopped answering. The probe may well be right.
	Failing Cause = "failing"
	// Unknown: the events do not say yet, or no longer.
	Unknown Cause = "unknown"
)

const (
	Liveness = "liveness"
	Startup  = "startup"
)

// Finding is one container of one pod that a probe killed.
type Finding struct {
	Pod       *corev1.Pod
	Container corev1.Container
	Probe     string // Liveness or Startup
	Cause     Cause
	Kills     int32
	Restarts  int32
	LastKill  time.Time
	Message   string
}

// The kubelet's own wording (pkg/kubelet/kuberuntime and pkg/kubelet/prober, seen on v1.37.0). Reworded events
// yield no finding or Unknown, never a wrong cause.
var (
	killRe      = regexp.MustCompile(`Container (\S+) failed (liveness|startup) probe, will be restarted`)
	unhealthyRe = regexp.MustCompile(`(?s)(Liveness|Startup) probe failed: (.*)`)
	fieldRe     = regexp.MustCompile(`^spec\.(?:initContainers|containers)\{(.+)\}$`)

	// a gRPC probe reports a port nobody listens on as a timeout, so this one is asked first
	refusedRe = regexp.MustCompile(`connection refused|connection reset by peer|failed to connect service|: EOF$`)
	timeoutRe = regexp.MustCompile(`timed out after|context deadline exceeded|Client\.Timeout exceeded|i/o timeout|health rpc did not complete within`)
)

type key struct{ uid, container, probe string }

type said struct {
	at    time.Time
	count int32
	text  string
}

// Find lists every container that a liveness or startup probe killed, newest kill first. Events of pods that are
// gone are left out: their probe may have been another one.
func Find(pods []corev1.Pod, events []corev1.Event) []Finding {
	kills, last := map[key]said{}, map[key]said{}
	for i := range events {
		e := &events[i]
		uid := string(e.InvolvedObject.UID)
		switch e.Reason {
		case "Killing":
			if m := killRe.FindStringSubmatch(e.Message); m != nil {
				k := key{uid, m[1], m[2]}
				s := kills[k]
				s.count += count(e)
				if at := when(e); at.After(s.at) {
					s.at = at
				}
				kills[k] = s
			}
		case "Unhealthy":
			f, m := fieldRe.FindStringSubmatch(e.InvolvedObject.FieldPath), unhealthyRe.FindStringSubmatch(e.Message)
			if f == nil || m == nil {
				continue
			}
			k := key{uid, f[1], strings.ToLower(m[1])}
			if at := when(e); at.After(last[k].at) {
				last[k] = said{at: at, text: strings.TrimSpace(m[2])}
			}
		}
	}
	var out []Finding
	for i := range pods {
		p := &pods[i]
		status := map[string]corev1.ContainerStatus{}
		for _, s := range append(append([]corev1.ContainerStatus{}, p.Status.InitContainerStatuses...), p.Status.ContainerStatuses...) {
			status[s.Name] = s
		}
		for _, c := range append(append([]corev1.Container{}, p.Spec.InitContainers...), p.Spec.Containers...) {
			for _, probe := range []string{Startup, Liveness} {
				k := key{string(p.UID), c.Name, probe}
				s, ok := kills[k]
				if !ok {
					continue
				}
				st := status[c.Name]
				out = append(out, Finding{Pod: p, Container: c, Probe: probe, Kills: s.count, Restarts: st.RestartCount,
					LastKill: s.at, Message: last[k].text, Cause: cause(c, probe, last[k].text, s.at, st)})
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].LastKill.After(out[j].LastKill) })
	return out
}

func cause(c corev1.Container, probe, msg string, kill time.Time, st corev1.ContainerStatus) Cause {
	switch {
	case msg == "":
		return Unknown
	case refusedRe.MatchString(msg):
		if probe == Startup {
			return SlowStart
		}
		if c.StartupProbe != nil {
			return Failing // it had passed its startup probe
		}
		never, known := neverAnswered(c, kill, st)
		if !known {
			return Unknown
		}
		if never {
			return SlowStart
		}
		return Failing
	case timeoutRe.MatchString(msg):
		return SlowAnswer
	}
	return Failing
}

// neverAnswered says whether the killed run ended at the liveness probe's first chance, which means no check of
// that run had passed. The first check runs less than one period after initialDelaySeconds, and a refused check
// takes no time, so the kill comes before delay + failureThreshold periods. One passed check moves it past that.
func neverAnswered(c corev1.Container, kill time.Time, st corev1.ContainerStatus) (never, known bool) {
	start, known := runStart(kill, st)
	if !known || c.LivenessProbe == nil {
		return false, false
	}
	return kill.Sub(start) <= Allowance(c.LivenessProbe)+time.Second, true
}

// runStart is when the run that ended with this kill had started. A container that is still stopping counts as
// running, so all three places are asked, the finished ones first: a new run may start in the second of the kill.
func runStart(kill time.Time, st corev1.ContainerStatus) (time.Time, bool) {
	for _, t := range []*corev1.ContainerStateTerminated{st.LastTerminationState.Terminated, st.State.Terminated} {
		// events carry whole seconds, so allow one on each side
		if t != nil && !kill.Before(t.StartedAt.Add(-time.Second)) && !kill.After(t.FinishedAt.Add(time.Second)) {
			return t.StartedAt.Time, true
		}
	}
	if r := st.State.Running; r != nil && !kill.Before(r.StartedAt.Time) {
		return r.StartedAt.Time, true
	}
	return time.Time{}, false // the pod no longer remembers that run
}

// Allowance is how long a container may stay silent after its start before p kills it.
func Allowance(p *corev1.Probe) time.Duration {
	return time.Duration(p.InitialDelaySeconds+p.FailureThreshold*p.PeriodSeconds) * time.Second
}

func count(e *corev1.Event) int32 {
	if e.Series != nil {
		return max(e.Series.Count, 1)
	}
	return max(e.Count, 1)
}

func when(e *corev1.Event) time.Time {
	switch {
	case e.Series != nil:
		return e.Series.LastObservedTime.Time
	case !e.LastTimestamp.IsZero():
		return e.LastTimestamp.Time
	}
	return e.EventTime.Time
}
