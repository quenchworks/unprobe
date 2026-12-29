// Package widen plans the opt-in fix: which probe of a workload's pod template gets more time, and how much. It
// changes nothing itself.
package widen

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	api "github.com/quenchworks/unprobe/src/api/v1alpha1"
	"github.com/quenchworks/unprobe/src/internal/judge"
)

// Caps bound what a probe can be widened to.
type Caps struct {
	Timeout time.Duration // timeoutSeconds
	Startup time.Duration // how long a startupProbe waits in all
}

const (
	factor     = 3 // per step; each step restarts the pods, so few large steps beat many small ones
	minStartup = time.Minute
)

// Field names a Change sets, as they are in a container.
const (
	startupProbe     = "startupProbe"
	startupThreshold = "startupProbe/failureThreshold"
	startupTimeout   = "startupProbe/timeoutSeconds"
	livenessTimeout  = "livenessProbe/timeoutSeconds"
)

// Change is one probe field to widen.
type Change struct {
	Container string
	Field     string
	From, To  int32
	Add       *corev1.Probe // for startupProbe: the probe to add
}

func (c Change) String() string {
	if c.Add != nil {
		return fmt.Sprintf("%s: startupProbe added, waits up to %s", c.Container, wait(c.Add))
	}
	return fmt.Sprintf("%s: %s %d->%d", c.Container, strings.ReplaceAll(c.Field, "/", "."), c.From, c.To)
}

func wait(p *corev1.Probe) time.Duration {
	return time.Duration(p.FailureThreshold*p.PeriodSeconds) * time.Second
}

// Plan is the change that answers cause on c, or nil when more time is not the answer or the cap is reached.
func Plan(c corev1.Container, probe string, cause judge.Cause, caps Caps) *Change {
	step := func(field string, from int32, most int32) *Change {
		if to := min(from*factor, most); to > from {
			return &Change{Container: c.Name, Field: field, From: from, To: to}
		}
		return nil
	}
	timeout := int32(caps.Timeout / time.Second)
	switch {
	case cause == judge.SlowAnswer && probe == judge.Liveness && c.LivenessProbe != nil:
		return step(livenessTimeout, c.LivenessProbe.TimeoutSeconds, timeout)
	case cause == judge.SlowAnswer && probe == judge.Startup && c.StartupProbe != nil:
		return step(startupTimeout, c.StartupProbe.TimeoutSeconds, timeout)
	case cause == judge.SlowStart && c.StartupProbe != nil:
		return step(startupThreshold, c.StartupProbe.FailureThreshold, int32(caps.Startup/time.Second)/max(c.StartupProbe.PeriodSeconds, 1))
	case cause == judge.SlowStart && c.LivenessProbe != nil:
		had := judge.Allowance(c.LivenessProbe)
		want := min(max(factor*had, minStartup), caps.Startup)
		if want <= had {
			return nil
		}
		// the same check with a longer wait: once it passes, the liveness probe takes over unchanged
		p := c.LivenessProbe.DeepCopy()
		p.InitialDelaySeconds = 0
		p.PeriodSeconds = max(p.PeriodSeconds, 1)
		period := time.Duration(p.PeriodSeconds) * time.Second
		p.FailureThreshold = int32((want + period - 1) / period)
		return &Change{Container: c.Name, Field: startupProbe, Add: p}
	}
	return nil
}

// Op is one JSON Patch (RFC 6902) operation.
type Op struct {
	Op    string `json:"op"`
	Path  string `json:"path"`
	Value any    `json:"value,omitempty"`
}

// Patch turns changes into one JSON patch on a workload with this pod template and these annotations: the new
// values, and the first ones in the widened annotation. Each write follows a test of what was read, so a probe
// that somebody changed in the meantime fails the patch instead of being overwritten.
func Patch(spec corev1.PodSpec, annotations map[string]string, changes []Change) ([]Op, error) {
	first, err := widened(annotations)
	if err != nil {
		return nil, err
	}
	var ops []Op
	for _, ch := range changes {
		base, ok := path(spec, ch.Container)
		if !ok {
			return nil, fmt.Errorf("container %s is not in the pod template", ch.Container)
		}
		ops = append(ops, Op{"test", base + "/name", ch.Container})
		k := ch.Container + "/" + ch.Field
		if ch.Add != nil {
			ops = append(ops, Op{"add", base + "/" + ch.Field, ch.Add})
			first[k] = nil
			continue
		}
		ops = append(ops, Op{"test", base + "/" + ch.Field, ch.From}, Op{"replace", base + "/" + ch.Field, ch.To})
		_, seen := first[k]
		_, added := first[ch.Container+"/"+startupProbe]
		if !seen && !(added && strings.HasPrefix(ch.Field, startupProbe)) {
			first[k] = &ch.From
		}
	}
	b, _ := json.Marshal(first)
	if annotations == nil {
		ops = append(ops, Op{"add", "/metadata/annotations", map[string]string{}})
	}
	return append(ops, Op{"add", annotation(api.WidenedAnnotation), string(b)}), nil
}

// Restore puts every first value back and drops unprobe's annotations. Under a Namespace opt-in it leaves
// widen=false, since dropping the key would hand the workload straight back to it.
func Restore(spec corev1.PodSpec, annotations map[string]string, namespaceOptIn bool) (ops []Op, done []string, err error) {
	first, err := widened(annotations)
	if err != nil {
		return nil, nil, err
	}
	for _, c := range append(append([]corev1.Container{}, spec.InitContainers...), spec.Containers...) {
		base, _ := path(spec, c.Name)
		for _, f := range []struct {
			field string
			has   bool
		}{
			{startupProbe, c.StartupProbe != nil},
			{startupThreshold, c.StartupProbe != nil},
			{startupTimeout, c.StartupProbe != nil},
			{livenessTimeout, c.LivenessProbe != nil},
		} {
			v, ok := first[c.Name+"/"+f.field]
			if !ok || !f.has {
				continue
			}
			if v == nil {
				ops = append(ops, Op{"test", base + "/name", c.Name}, Op{Op: "remove", Path: base + "/" + f.field})
				done = append(done, c.Name+": startupProbe removed")
				continue
			}
			ops = append(ops, Op{"test", base + "/name", c.Name}, Op{"replace", base + "/" + f.field, *v})
			done = append(done, fmt.Sprintf("%s: %s %d", c.Name, strings.ReplaceAll(f.field, "/", "."), *v))
		}
	}
	for _, k := range []string{api.RestoreAnnotation, api.WidenedAnnotation, api.WidenAnnotation} {
		if _, ok := annotations[k]; ok {
			ops = append(ops, Op{Op: "remove", Path: annotation(k)})
		}
	}
	if namespaceOptIn {
		ops = append(ops, Op{"add", annotation(api.WidenAnnotation), "false"})
	}
	return ops, done, nil
}

func widened(annotations map[string]string) (map[string]*int32, error) {
	m := map[string]*int32{}
	if v := annotations[api.WidenedAnnotation]; v != "" {
		if err := json.Unmarshal([]byte(v), &m); err != nil {
			return nil, fmt.Errorf("%s: %w", api.WidenedAnnotation, err)
		}
	}
	return m, nil
}

func path(spec corev1.PodSpec, container string) (string, bool) {
	for i, c := range spec.InitContainers {
		if c.Name == container {
			return fmt.Sprintf("/spec/template/spec/initContainers/%d", i), true
		}
	}
	for i, c := range spec.Containers {
		if c.Name == container {
			return fmt.Sprintf("/spec/template/spec/containers/%d", i), true
		}
	}
	return "", false
}

func annotation(k string) string {
	return "/metadata/annotations/" + strings.ReplaceAll(strings.ReplaceAll(k, "~", "~0"), "/", "~1")
}
