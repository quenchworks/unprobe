package judge

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Messages as a v1.37.0 kubelet sent them in kind, or as its prober package formats them.
const (
	refused  = `Get "http://10.244.0.6:8080/": dial tcp 10.244.0.6:8080: connect: connection refused`
	execSlow = `command timed out: "sh -c sleep 2" timed out after 1s`
	httpSlow = `Get "http://10.244.0.6:8080/": context deadline exceeded (Client.Timeout exceeded while awaiting headers)`
	grpcDown = `timeout: failed to connect service "10.244.0.6:8080" within 1s: context deadline exceeded`
	status   = `HTTP probe failed with statuscode: 500`
)

func TestCause(t *testing.T) {
	start := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, probe, msg string
		ran              time.Duration // the killed run; 0: it has not ended yet
		startup          bool
		want             Cause
	}{
		{"refused at the first chance", Liveness, refused, 12 * time.Second, false, SlowStart},
		{"refused after it had answered", Liveness, refused, 40 * time.Second, false, Failing},
		{"refused after its startup probe passed", Liveness, refused, 12 * time.Second, true, Failing},
		{"refused, still stopping", Liveness, refused, 0, false, Unknown},
		{"startup probe gave up", Startup, refused, 60 * time.Second, true, SlowStart},
		{"exec timed out", Liveness, execSlow, 12 * time.Second, false, SlowAnswer},
		{"http timed out", Liveness, httpSlow, 90 * time.Second, false, SlowAnswer},
		{"grpc port closed is not a slow answer", Liveness, grpcDown, 90 * time.Second, false, Failing},
		{"error answer at the first chance", Liveness, status, 12 * time.Second, false, Failing},
		{"no message", Liveness, "", 12 * time.Second, false, Unknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := corev1.Container{Name: "app", LivenessProbe: &corev1.Probe{PeriodSeconds: 5, FailureThreshold: 3, TimeoutSeconds: 1}}
			if tc.startup {
				c.StartupProbe = &corev1.Probe{PeriodSeconds: 5, FailureThreshold: 12}
			}
			st := corev1.ContainerStatus{Name: "app", RestartCount: 4}
			kill := start.Add(max(tc.ran, time.Second))
			if tc.ran > 0 {
				st.LastTerminationState.Terminated = &corev1.ContainerStateTerminated{StartedAt: metav1.NewTime(start), FinishedAt: metav1.NewTime(kill.Add(2 * time.Second))}
			}
			pod := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", UID: "u"}, Spec: corev1.PodSpec{Containers: []corev1.Container{c}},
				Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{st}}}
			title := map[string]string{Liveness: "Liveness", Startup: "Startup"}[tc.probe]
			events := []corev1.Event{
				{Reason: "Killing", Message: "Container app failed " + tc.probe + " probe, will be restarted", Count: 3,
					LastTimestamp: metav1.NewTime(kill), InvolvedObject: corev1.ObjectReference{UID: "u"}},
				// a container stopped for a rollout, and a kill in a pod that is gone: neither counts
				{Reason: "Killing", Message: "Stopping container app", Count: 9, LastTimestamp: metav1.NewTime(kill), InvolvedObject: corev1.ObjectReference{UID: "u"}},
				{Reason: "Killing", Message: "Container app failed liveness probe, will be restarted", Count: 9,
					LastTimestamp: metav1.NewTime(kill), InvolvedObject: corev1.ObjectReference{UID: "gone"}},
			}
			if tc.msg != "" {
				events = append(events, corev1.Event{Reason: "Unhealthy", Message: title + " probe failed: " + tc.msg, LastTimestamp: metav1.NewTime(kill),
					InvolvedObject: corev1.ObjectReference{UID: "u", FieldPath: "spec.containers{app}"}})
			}
			got := Find([]corev1.Pod{pod}, events)
			if len(got) != 1 {
				t.Fatalf("findings = %d, want 1", len(got))
			}
			if f := got[0]; f.Cause != tc.want || f.Kills != 3 || f.Restarts != 4 || f.Message != tc.msg {
				t.Errorf("got %q, kills %d, restarts %d, message %q; want %q", f.Cause, f.Kills, f.Restarts, f.Message, tc.want)
			}
		})
	}
}
