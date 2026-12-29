package widen

import (
	"encoding/json"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	jsonpatch "gopkg.in/evanphx/json-patch.v4"

	api "github.com/quenchworks/unprobe/src/api/v1alpha1"
	"github.com/quenchworks/unprobe/src/internal/judge"
)

var caps = Caps{Timeout: 30 * time.Second, Startup: 10 * time.Minute}

func container(startup *corev1.Probe) corev1.Container {
	return corev1.Container{Name: "app", StartupProbe: startup,
		LivenessProbe: &corev1.Probe{ProbeHandler: corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{"true"}}},
			InitialDelaySeconds: 7, PeriodSeconds: 5, TimeoutSeconds: 1, FailureThreshold: 3, SuccessThreshold: 1}}
}

func TestPlan(t *testing.T) {
	startup := func(threshold int32) *corev1.Probe {
		return &corev1.Probe{PeriodSeconds: 5, TimeoutSeconds: 1, FailureThreshold: threshold}
	}
	slowest := container(nil)
	slowest.LivenessProbe.TimeoutSeconds = 30
	patient := container(nil)
	patient.LivenessProbe.InitialDelaySeconds = 3600
	for _, tc := range []struct {
		name  string
		c     corev1.Container
		probe string
		cause judge.Cause
		want  string // "" for no change
	}{
		{"slow start", container(nil), judge.Liveness, judge.SlowStart, "app: startupProbe added, waits up to 1m10s"},
		{"slow start with a startup probe", container(startup(12)), judge.Startup, judge.SlowStart, "app: startupProbe.failureThreshold 12->36"},
		{"startup wait is capped", container(startup(100)), judge.Startup, judge.SlowStart, "app: startupProbe.failureThreshold 100->120"},
		{"startup wait at the cap", container(startup(120)), judge.Startup, judge.SlowStart, ""},
		{"already waits longer than the cap", patient, judge.Liveness, judge.SlowStart, ""},
		{"slow answer", container(nil), judge.Liveness, judge.SlowAnswer, "app: livenessProbe.timeoutSeconds 1->3"},
		{"slow answer while starting", container(startup(12)), judge.Startup, judge.SlowAnswer, "app: startupProbe.timeoutSeconds 1->3"},
		{"timeout at the cap", slowest, judge.Liveness, judge.SlowAnswer, ""},
		{"failing is never touched", container(nil), judge.Liveness, judge.Failing, ""},
		{"unknown is never touched", container(nil), judge.Liveness, judge.Unknown, ""},
	} {
		got := ""
		if ch := Plan(tc.c, tc.probe, tc.cause, caps); ch != nil {
			got = ch.String()
		}
		if got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

type workload struct {
	Metadata struct {
		Annotations map[string]string `json:"annotations,omitempty"`
	} `json:"metadata"`
	Spec struct {
		Template struct {
			Spec corev1.PodSpec `json:"spec"`
		} `json:"template"`
	} `json:"spec"`
}

func apply(t *testing.T, w workload, ops []Op) workload {
	t.Helper()
	doc, _ := json.Marshal(w)
	raw, _ := json.Marshal(ops)
	p, err := jsonpatch.DecodePatch(raw)
	if err != nil {
		t.Fatal(err)
	}
	doc, err = p.Apply(doc)
	if err != nil {
		t.Fatalf("apply %s: %v", raw, err)
	}
	var out workload
	if err := json.Unmarshal(doc, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// Two steps per cause, then a restore: everything is as it was, and no annotation of ours is left.
func TestPatchAndRestore(t *testing.T) {
	for _, nsOptIn := range []bool{false, true} {
		var w workload
		w.Spec.Template.Spec.Containers = []corev1.Container{{Name: "sidecar"}, container(nil)}
		first, _ := json.Marshal(w.Spec)
		for i, cause := range []judge.Cause{judge.SlowStart, judge.SlowStart, judge.SlowAnswer, judge.SlowAnswer} {
			probe := judge.Liveness
			if i == 1 {
				probe = judge.Startup
			}
			ch := Plan(w.Spec.Template.Spec.Containers[1], probe, cause, caps)
			if ch == nil {
				t.Fatalf("step %d: no change", i)
			}
			ops, err := Patch(w.Spec.Template.Spec, w.Metadata.Annotations, []Change{*ch})
			if err != nil {
				t.Fatal(err)
			}
			w = apply(t, w, ops)
		}
		c := w.Spec.Template.Spec.Containers[1]
		if c.StartupProbe.FailureThreshold != 42 || c.StartupProbe.InitialDelaySeconds != 0 || c.StartupProbe.Exec == nil || c.LivenessProbe.TimeoutSeconds != 9 {
			t.Errorf("after four steps: %+v, liveness timeout %d", c.StartupProbe, c.LivenessProbe.TimeoutSeconds)
		}
		if got, want := w.Metadata.Annotations[api.WidenedAnnotation], `{"app/livenessProbe/timeoutSeconds":1,"app/startupProbe":null}`; got != want {
			t.Errorf("widened = %s, want %s", got, want)
		}
		w.Metadata.Annotations[api.RestoreAnnotation] = "true"
		w.Metadata.Annotations["mine"] = "stays"
		ops, done, err := Restore(w.Spec.Template.Spec, w.Metadata.Annotations, nsOptIn)
		if err != nil || len(done) != 2 {
			t.Fatalf("restore: %v, %v", done, err)
		}
		w = apply(t, w, ops)
		if now, _ := json.Marshal(w.Spec); string(now) != string(first) {
			t.Errorf("after restore:\n%s\nwant\n%s", now, first)
		}
		want := map[string]string{"mine": "stays"}
		if nsOptIn {
			want[api.WidenAnnotation] = "false"
		}
		if got, _ := json.Marshal(w.Metadata.Annotations); string(got) != func() string { b, _ := json.Marshal(want); return string(b) }() {
			t.Errorf("annotations after restore: %s", got)
		}
	}
}

// Somebody changed the timeout after it was read: the patch must fail, not overwrite it.
func TestPatchTestsWhatItRead(t *testing.T) {
	var w workload
	w.Spec.Template.Spec.Containers = []corev1.Container{container(nil)}
	ch := Plan(w.Spec.Template.Spec.Containers[0], judge.Liveness, judge.SlowAnswer, caps)
	ops, err := Patch(w.Spec.Template.Spec, nil, []Change{*ch})
	if err != nil {
		t.Fatal(err)
	}
	w.Spec.Template.Spec.Containers[0].LivenessProbe.TimeoutSeconds = 10
	doc, _ := json.Marshal(w)
	raw, _ := json.Marshal(ops)
	p, _ := jsonpatch.DecodePatch(raw)
	if _, err := p.Apply(doc); err == nil {
		t.Error("the patch overwrote a value it had not read")
	}
}
