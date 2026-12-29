// Package top is `unprobe top`: one pass over the cluster that lists containers killed by a liveness or startup
// probe, newest kill first. It also holds the reads the operator shares.
package top

import (
	"context"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/duration"
	"k8s.io/client-go/kubernetes"

	"github.com/quenchworks/unprobe/src/internal/judge"
	"github.com/quenchworks/unprobe/src/internal/widen"
)

// Read lists the pods in namespace ("" for all) and the kubelet's events about probes.
func Read(ctx context.Context, kube kubernetes.Interface, namespace string) ([]corev1.Pod, []corev1.Event, error) {
	pods, err := kube.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, nil, fmt.Errorf("list pods: %w", err)
	}
	var events []corev1.Event
	for _, reason := range []string{"Killing", "Unhealthy"} {
		l, err := kube.CoreV1().Events(namespace).List(ctx, metav1.ListOptions{FieldSelector: "involvedObject.kind=Pod,reason=" + reason})
		if err != nil {
			return nil, nil, fmt.Errorf("list events: %w", err)
		}
		events = append(events, l.Items...)
	}
	return pods.Items, events, nil
}

// Advice is the one-line answer for a container killed by probe because of cause.
func Advice(c corev1.Container, probe string, cause judge.Cause, caps widen.Caps) string {
	var s string
	ch := widen.Plan(c, probe, cause, caps)
	switch {
	case ch != nil && ch.Add != nil:
		s = fmt.Sprintf("add a startupProbe that waits up to %s", time.Duration(ch.Add.FailureThreshold*ch.Add.PeriodSeconds)*time.Second)
	case ch != nil:
		s = fmt.Sprintf("raise %s to %d", strings.ReplaceAll(ch.Field, "/", "."), ch.To)
	case cause == judge.SlowStart:
		return "still silent at the longest wait: check the probe's port and path"
	case cause == judge.SlowAnswer:
		s = "still too slow at the longest timeout: make the check cheaper"
	case cause == judge.Failing:
		return "not a matter of time: read the container's log"
	default:
		return "cause not known yet"
	}
	if _, ok := c.Resources.Limits[corev1.ResourceCPU]; ok && cause == judge.SlowAnswer {
		s += "; the CPU limit may be the reason"
	}
	return s
}

// Run prints the first n findings.
func Run(ctx context.Context, kube kubernetes.Interface, namespace string, n int, caps widen.Caps, w io.Writer) error {
	pods, events, err := Read(ctx, kube, namespace)
	if err != nil {
		return err
	}
	found := judge.Find(pods, events)
	if len(found) == 0 {
		_, err := fmt.Fprintln(w, "no container was killed by a liveness or startup probe, as far as the cluster's events go back")
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAMESPACE\tPOD\tCONTAINER\tPROBE\tKILLS\tLAST\tCAUSE\tADVICE")
	for _, f := range found[:min(n, len(found))] {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%s\t%s\t%s\n", f.Pod.Namespace, f.Pod.Name, f.Container.Name, f.Probe, f.Kills,
			duration.HumanDuration(time.Since(f.LastKill)), f.Cause, Advice(f.Container, f.Probe, f.Cause, caps))
	}
	return tw.Flush()
}
