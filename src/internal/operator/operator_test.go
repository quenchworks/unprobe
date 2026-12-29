package operator

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/quenchworks/unprobe/src/internal/judge"
	"github.com/quenchworks/unprobe/src/internal/widen"
)

func TestRemember(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	cut := now.Add(-time.Hour)
	pod := func(restarts int32, died time.Time, reason string) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", UID: "u"}, Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
			Name: "app", RestartCount: restarts,
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: reason, FinishedAt: metav1.NewTime(died)}}}}}}
	}
	f := judge.Finding{Pod: pod(3, now.Add(-2*time.Hour), "Error"), Container: corev1.Container{Name: "app"}, Probe: judge.Liveness,
		Cause: judge.SlowStart, Kills: 3, Restarts: 3, LastKill: now.Add(-2 * time.Hour), Message: "refused"}
	known := map[string]judge.Finding{"u/app/liveness": f}

	if got := remember(known, nil, []corev1.Pod{*pod(3, now.Add(-2*time.Hour), "Error")}, cut); len(got) != 0 {
		t.Error("a kill older than the keep period still counts")
	}
	if got := remember(known, nil, nil, cut); len(got) != 0 {
		t.Error("a pod that is gone still counts")
	}
	if got := remember(known, nil, []corev1.Pod{*pod(9, now, "OOMKilled")}, cut); len(got) != 0 {
		t.Error("an OOM kill kept the finding alive")
	}
	// no events any more, but the container goes on crashing
	got := remember(known, nil, []corev1.Pod{*pod(9, now, "Error")}, cut)["u/app/liveness"]
	if got.Kills != 3 || got.Restarts != 9 || !got.LastKill.Equal(now) {
		t.Errorf("still crashing: %+v", got)
	}
	// a new kill whose cause is not known yet keeps the cause known before
	n := f
	n.Cause, n.Message, n.Kills, n.LastKill = judge.Unknown, "", 1, now
	got = remember(known, []judge.Finding{n}, []corev1.Pod{*pod(3, now, "Error")}, cut)["u/app/liveness"]
	if got.Cause != judge.SlowStart || got.Message != "refused" || got.Kills != 3 || !got.LastKill.Equal(now) {
		t.Errorf("still stopping: %+v", got)
	}
}

// A pod from before the last change keeps being killed during the rollout. That must not widen again.
func TestPlanIgnoresOldPods(t *testing.T) {
	c := func(timeout int32) corev1.Container {
		return corev1.Container{Name: "app", LivenessProbe: &corev1.Probe{PeriodSeconds: 5, FailureThreshold: 3, TimeoutSeconds: timeout}}
	}
	spec := corev1.PodSpec{Containers: []corev1.Container{c(3)}}
	found := func(timeout int32) []judge.Finding {
		return []judge.Finding{{Container: c(timeout), Probe: judge.Liveness, Cause: judge.SlowAnswer}}
	}
	caps := widen.Caps{Timeout: 30 * time.Second, Startup: 10 * time.Minute}
	if got := plan(spec, found(1), nil, caps); len(got) != 0 {
		t.Errorf("an old pod caused %v", got)
	}
	if got := plan(spec, found(3), nil, caps); len(got) != 1 || got[0].To != 9 {
		t.Errorf("a current pod caused %v, want 3->9", got)
	}
	if got := plan(spec, found(3), []string{"app"}, caps); len(got) != 0 {
		t.Errorf("an excluded container was changed: %v", got)
	}
}
