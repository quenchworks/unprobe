// Package operator is unprobe's control loop: each tick it reads pods and the kubelet's events about them, and
// keeps one ProbeReport per workload whose liveness or startup probe killed a container. It has no node agent
// and never talks to a kubelet.
package operator

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	api "github.com/quenchworks/unprobe/src/api/v1alpha1"
	"github.com/quenchworks/unprobe/src/internal/judge"
	"github.com/quenchworks/unprobe/src/internal/top"
	"github.com/quenchworks/unprobe/src/internal/widen"
)

// Config is what the operator's flags set.
type Config struct {
	Interval time.Duration
	Keep     time.Duration // how long a kill counts
	Widen    bool          // false: never patch, only propose
	Caps     widen.Caps
}

type workloadKey struct{ Namespace, Kind, Name string }

func (k workloadKey) String() string { return k.Namespace + "/" + k.Kind + "/" + k.Name }

var workloadGVR = map[string]schema.GroupVersionResource{
	"Deployment":  {Group: "apps", Version: "v1", Resource: "deployments"},
	"StatefulSet": {Group: "apps", Version: "v1", Resource: "statefulsets"},
	"DaemonSet":   {Group: "apps", Version: "v1", Resource: "daemonsets"},
	"ReplicaSet":  {Group: "apps", Version: "v1", Resource: "replicasets"},
	"Job":         {Group: "batch", Version: "v1", Resource: "jobs"},
	"Pod":         {Version: "v1", Resource: "pods"},
}

type operator struct {
	cfg     Config
	kube    kubernetes.Interface
	dyn     dynamic.Interface
	known   map[string]judge.Finding // by pod UID, container and probe: outlives the events
	kills   map[workloadKey]int32    // last reported count, so an Event fires once per new kill
	rsOwner map[string]string
}

// Run reconciles every Interval until ctx ends.
func Run(ctx context.Context, cfg Config, kube kubernetes.Interface, dyn dynamic.Interface) error {
	o := &operator{cfg: cfg, kube: kube, dyn: dyn, known: map[string]judge.Finding{}, kills: map[workloadKey]int32{}, rsOwner: map[string]string{}}
	t := time.NewTicker(cfg.Interval)
	defer t.Stop()
	for {
		if err := o.reconcile(ctx, time.Now()); err != nil {
			slog.Warn("reconcile", "err", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

func (o *operator) reconcile(ctx context.Context, now time.Time) error {
	pods, events, err := top.Read(ctx, o.kube, "")
	if err != nil {
		return err
	}
	o.known = remember(o.known, judge.Find(pods, events), pods, now.Add(-o.cfg.Keep))
	if o.cfg.Widen {
		o.restoreAll(ctx)
	}
	byWorkload := map[workloadKey][]judge.Finding{}
	for _, f := range o.known {
		wk, err := o.workload(ctx, f.Pod)
		if apierrors.IsNotFound(err) {
			continue // a pod outliving its deleted ReplicaSet, on its way out
		}
		if err != nil {
			slog.Warn("owner", "pod", f.Pod.Namespace+"/"+f.Pod.Name, "err", err)
			continue
		}
		byWorkload[wk] = append(byWorkload[wk], f)
	}
	reports, err := o.dyn.Resource(api.ProbeReportResource).List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("list reports: %w", err)
	}
	current := map[workloadKey]*unstructured.Unstructured{}
	for i := range reports.Items {
		r := &reports.Items[i]
		kind, _, _ := unstructured.NestedString(r.Object, "status", "workload", "kind")
		name, _, _ := unstructured.NestedString(r.Object, "status", "workload", "name")
		if wk := (workloadKey{r.GetNamespace(), kind, name}); kind != "" {
			current[wk] = r
			if _, ok := byWorkload[wk]; !ok {
				byWorkload[wk] = nil // its probes are quiet now: say so
			}
		}
	}
	for wk, found := range byWorkload {
		st := status(wk, found, o.cfg.Caps)
		if st.Kills > o.kills[wk] {
			o.event(ctx, wk, corev1.EventTypeWarning, "KilledByProbe", fmt.Sprintf("probes killed containers %d time(s); %s", st.Kills, st.Recommendation))
		}
		o.kills[wk] = st.Kills
		if len(found) > 0 {
			msg, proposed, err := o.remediate(ctx, wk, found)
			if err != nil {
				slog.Warn("widen", "workload", wk.String(), "err", err)
			}
			st.ProposedPatch = proposed
			if msg != "" {
				st.LastAction = &api.Action{Time: now.UTC().Format(time.RFC3339), Message: msg}
				o.event(ctx, wk, corev1.EventTypeNormal, "ProbeWidened", msg)
			}
		}
		if err := o.writeReport(ctx, now, wk, current[wk], st); err != nil {
			slog.Warn("report", "workload", wk.String(), "err", err)
		}
	}
	return nil
}

// remember merges this tick's findings into the known ones. The kubelet sends few events about a container that
// keeps crashing, and the API server drops them after an hour, so a finding stays while its pod exists and its
// container goes on restarting, up to one keep period after the last sign of it.
func remember(known map[string]judge.Finding, found []judge.Finding, pods []corev1.Pod, cut time.Time) map[string]judge.Finding {
	live := map[string]*corev1.Pod{}
	for i := range pods {
		live[string(pods[i].UID)] = &pods[i]
	}
	out := map[string]judge.Finding{}
	for k, f := range known {
		p, ok := live[string(f.Pod.UID)]
		if !ok {
			continue
		}
		f.Pod = p
		for _, s := range append(append([]corev1.ContainerStatus{}, p.Status.InitContainerStatuses...), p.Status.ContainerStatuses...) {
			if s.Name == f.Container.Name && s.RestartCount > f.Restarts {
				f.Restarts = s.RestartCount
				if t := s.LastTerminationState.Terminated; t != nil && t.Reason != "OOMKilled" && t.FinishedAt.After(f.LastKill) {
					f.LastKill = t.FinishedAt.Time
				}
			}
		}
		out[k] = f
	}
	for _, f := range found {
		k := string(f.Pod.UID) + "/" + f.Container.Name + "/" + f.Probe
		if old, ok := out[k]; ok {
			if f.Cause == judge.Unknown { // still stopping, or the events are thinning out
				f.Cause, f.Message = old.Cause, old.Message
			}
			f.Kills = max(f.Kills, old.Kills)
			if old.LastKill.After(f.LastKill) {
				f.LastKill = old.LastKill
			}
		}
		out[k] = f
	}
	for k, f := range out {
		if f.LastKill.Before(cut) {
			delete(out, k)
		}
	}
	return out
}

// status sums the findings of a workload's pods.
func status(wk workloadKey, found []judge.Finding, caps widen.Caps) api.ProbeReportStatus {
	st := api.ProbeReportStatus{Workload: api.WorkloadRef{Kind: wk.Kind, Name: wk.Name}, Recommendation: "no kills by a probe"}
	sort.Slice(found, func(i, j int) bool {
		a, b := found[i], found[j]
		if !a.LastKill.Equal(b.LastKill) {
			return a.LastKill.After(b.LastKill)
		}
		return a.Pod.Name+a.Container.Name+a.Probe < b.Pod.Name+b.Container.Name+b.Probe
	})
	at := map[string]int{}
	var advice []string
	for _, f := range found {
		st.Kills += f.Kills
		k := f.Container.Name + "/" + f.Probe
		i, ok := at[k]
		if !ok { // the newest kill speaks for the check
			i = len(st.Checks)
			at[k] = i
			st.Checks = append(st.Checks, api.Check{Container: f.Container.Name, Probe: f.Probe, Cause: string(f.Cause),
				LastKill: f.LastKill.UTC().Format(time.RFC3339), Message: f.Message})
			advice = append(advice, f.Container.Name+": "+top.Advice(f.Container, f.Probe, f.Cause, caps))
		}
		st.Checks[i].Kills += f.Kills
		st.Checks[i].Restarts += f.Restarts
	}
	if len(advice) > 0 {
		slices.Sort(advice)
		st.Recommendation = strings.Join(slices.Compact(advice), "; ")
	}
	return st
}

// workload names the pod's controller: a Deployment through its ReplicaSet, else the owner, else the pod.
func (o *operator) workload(ctx context.Context, p *corev1.Pod) (workloadKey, error) {
	ref := metav1.GetControllerOf(p)
	if ref == nil {
		return workloadKey{p.Namespace, "Pod", p.Name}, nil
	}
	if ref.Kind != "ReplicaSet" {
		return workloadKey{p.Namespace, ref.Kind, ref.Name}, nil
	}
	k := p.Namespace + "/" + ref.Name
	dep, ok := o.rsOwner[k]
	if !ok {
		rs, err := o.kube.AppsV1().ReplicaSets(p.Namespace).Get(ctx, ref.Name, metav1.GetOptions{})
		if err != nil {
			return workloadKey{}, err
		}
		if c := metav1.GetControllerOf(rs); c != nil && c.Kind == "Deployment" {
			dep = c.Name
		}
		o.rsOwner[k] = dep // ponytail: never evicted; one short string per ReplicaSet ever seen
	}
	if dep == "" {
		return workloadKey{p.Namespace, "ReplicaSet", ref.Name}, nil
	}
	return workloadKey{p.Namespace, "Deployment", dep}, nil
}

func reportName(wk workloadKey) string {
	n := strings.ToLower(wk.Kind) + "-" + wk.Name
	if len(n) > 253 {
		n = n[:253]
	}
	return n
}

// writeReport creates the ProbeReport if there is none (owned by its workload, so it goes when the workload does)
// and writes the status through its subresource when something other than the time changed.
func (o *operator) writeReport(ctx context.Context, now time.Time, wk workloadKey, cur *unstructured.Unstructured, st api.ProbeReportStatus) error {
	rc := o.dyn.Resource(api.ProbeReportResource).Namespace(wk.Namespace)
	old := api.ProbeReportStatus{}
	if cur == nil {
		obj := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": api.GroupVersion.String(),
			"kind":       "ProbeReport",
			"metadata": map[string]any{
				"name": reportName(wk), "namespace": wk.Namespace,
				"labels": map[string]any{api.KindLabel: wk.Kind},
			},
		}}
		// ponytail: an owner kind outside workloadGVR (a custom controller) gets an ownerless report
		if gvr, ok := workloadGVR[wk.Kind]; ok {
			w, err := o.dyn.Resource(gvr).Namespace(wk.Namespace).Get(ctx, wk.Name, metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				return nil // an ownerless report for a deleted workload would never be cleaned up
			}
			if err == nil {
				obj.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: w.GetAPIVersion(), Kind: w.GetKind(), Name: w.GetName(), UID: w.GetUID()}})
			}
		}
		var err error
		cur, err = rc.Create(ctx, obj, metav1.CreateOptions{})
		if apierrors.IsAlreadyExists(err) { // made in an earlier tick that did not get to its status
			cur, err = rc.Get(ctx, reportName(wk), metav1.GetOptions{})
		}
		if err != nil {
			return err
		}
	} else if m, ok, _ := unstructured.NestedMap(cur.Object, "status"); ok {
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(m, &old); err != nil {
			return err
		}
	}
	if st.LastAction == nil {
		st.LastAction = old.LastAction
	}
	if st.Updated = old.Updated; reflect.DeepEqual(st, old) {
		return nil
	}
	st.Updated = now.UTC().Format(time.RFC3339)
	b, _ := json.Marshal(st)
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	cur.Object["status"] = m
	_, err := rc.UpdateStatus(ctx, cur, metav1.UpdateOptions{})
	return err
}

func (o *operator) event(ctx context.Context, wk workloadKey, typ, reason, msg string) {
	now := metav1.Now()
	apiVersion := "apps/v1"
	switch wk.Kind {
	case "Job":
		apiVersion = "batch/v1"
	case "Pod":
		apiVersion = "v1"
	}
	_, err := o.kube.CoreV1().Events(wk.Namespace).Create(ctx, &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{GenerateName: strings.ToLower(wk.Name) + "-", Namespace: wk.Namespace},
		InvolvedObject: corev1.ObjectReference{APIVersion: apiVersion, Kind: wk.Kind, Name: wk.Name, Namespace: wk.Namespace},
		Type:           typ, Reason: reason, Message: msg,
		Source:         corev1.EventSource{Component: "unprobe"},
		FirstTimestamp: now, LastTimestamp: now, Count: 1,
	}, metav1.CreateOptions{})
	if err != nil {
		slog.Warn("event", "workload", wk.String(), "reason", reason, "err", err)
	}
}
