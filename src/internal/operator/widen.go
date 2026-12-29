package operator

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	api "github.com/quenchworks/unprobe/src/api/v1alpha1"
	"github.com/quenchworks/unprobe/src/internal/judge"
	"github.com/quenchworks/unprobe/src/internal/widen"
)

var namespaceGVR = schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}

// templated kinds carry a pod template the operator can patch. A probe cannot change on a running pod, so a bare
// Pod or a Job is only reported.
var templated = map[string]bool{"Deployment": true, "StatefulSet": true, "DaemonSet": true}

func template(obj *unstructured.Unstructured) (spec corev1.PodSpec, err error) {
	m, _, _ := unstructured.NestedMap(obj.Object, "spec", "template", "spec")
	err = runtime.DefaultUnstructuredConverter.FromUnstructured(m, &spec)
	return spec, err
}

// remediate plans more time for every probe that ran out of it. With widen=true on the workload (or its
// Namespace, unless the workload says otherwise) it applies the plan; else it returns the patch as proposed.
func (o *operator) remediate(ctx context.Context, wk workloadKey, found []judge.Finding) (msg, proposed string, err error) {
	if !templated[wk.Kind] {
		return "", "", nil
	}
	rc := o.dyn.Resource(workloadGVR[wk.Kind]).Namespace(wk.Namespace)
	obj, err := rc.Get(ctx, wk.Name, metav1.GetOptions{})
	if err != nil {
		return "", "", err
	}
	spec, err := template(obj)
	if err != nil {
		return "", "", err
	}
	ann := map[string]string{}
	if ns, err := o.dyn.Resource(namespaceGVR).Get(ctx, wk.Namespace, metav1.GetOptions{}); err == nil {
		for _, k := range []string{api.WidenAnnotation, api.ExcludeContainersAnnotation} {
			if v, ok := ns.GetAnnotations()[k]; ok {
				ann[k] = v
			}
		}
	}
	for k, v := range obj.GetAnnotations() {
		ann[k] = v // the workload's own value wins, so widen=false opts out of a Namespace opt-in
	}
	excluded := strings.FieldsFunc(ann[api.ExcludeContainersAnnotation], func(r rune) bool { return r == ',' || r == ' ' })
	changes := plan(spec, found, excluded, o.cfg.Caps)
	if len(changes) == 0 {
		return "", "", nil
	}
	ops, err := widen.Patch(spec, obj.GetAnnotations(), changes)
	if err != nil {
		return "", "", err
	}
	b, _ := json.Marshal(ops)
	if !o.cfg.Widen || ann[api.WidenAnnotation] != "true" {
		return "", string(b), nil
	}
	if _, err := rc.Patch(ctx, wk.Name, types.JSONPatchType, b, metav1.PatchOptions{}); err != nil {
		return "", string(b), fmt.Errorf("patch %s: %w", wk, err)
	}
	var done []string
	for _, c := range changes {
		done = append(done, c.String())
	}
	return "gave probes more time: " + strings.Join(done, ", "), "", nil
}

// plan answers the findings of pods that run the template's probes. A pod from before the last change says
// nothing about the values the template has now.
func plan(spec corev1.PodSpec, found []judge.Finding, excluded []string, caps widen.Caps) []widen.Change {
	var out []widen.Change
	for _, c := range append(append([]corev1.Container{}, spec.InitContainers...), spec.Containers...) {
		for _, f := range found { // newest kill first
			if f.Container.Name != c.Name || slices.Contains(excluded, c.Name) ||
				!reflect.DeepEqual(f.Container.LivenessProbe, c.LivenessProbe) || !reflect.DeepEqual(f.Container.StartupProbe, c.StartupProbe) {
				continue
			}
			if ch := widen.Plan(c, f.Probe, f.Cause, caps); ch != nil {
				out = append(out, *ch)
				break // one change per container at a time
			}
		}
	}
	return out
}

// restoreAll puts back the first values on every workload that carries restore=true, listing each kind once a
// tick.
func (o *operator) restoreAll(ctx context.Context) {
	for kind := range templated {
		list, err := o.dyn.Resource(workloadGVR[kind]).List(ctx, metav1.ListOptions{})
		if err != nil {
			slog.Warn("restore list", "kind", kind, "err", err)
			continue
		}
		for i := range list.Items {
			obj := &list.Items[i]
			if obj.GetAnnotations()[api.RestoreAnnotation] != "true" {
				continue
			}
			wk := workloadKey{obj.GetNamespace(), kind, obj.GetName()}
			msg, err := o.restore(ctx, wk, obj)
			if err != nil {
				slog.Warn("restore", "workload", wk.String(), "err", err)
				continue
			}
			o.event(ctx, wk, corev1.EventTypeNormal, "ProbeRestored", msg)
		}
	}
}

func (o *operator) restore(ctx context.Context, wk workloadKey, obj *unstructured.Unstructured) (string, error) {
	spec, err := template(obj)
	if err != nil {
		return "", err
	}
	// without this answer the workload could be handed straight back to a Namespace opt-in
	ns, err := o.dyn.Resource(namespaceGVR).Get(ctx, wk.Namespace, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	ops, done, err := widen.Restore(spec, obj.GetAnnotations(), ns.GetAnnotations()[api.WidenAnnotation] == "true")
	if err != nil {
		return "", err
	}
	b, _ := json.Marshal(ops)
	if _, err := o.dyn.Resource(workloadGVR[wk.Kind]).Namespace(wk.Namespace).Patch(ctx, wk.Name, types.JSONPatchType, b, metav1.PatchOptions{}); err != nil {
		return "", fmt.Errorf("patch %s: %w", wk, err)
	}
	if len(done) == 0 {
		return "restore: nothing recorded to put back, opt-in removed", nil
	}
	return "put the first probe values back: " + strings.Join(done, ", "), nil
}
