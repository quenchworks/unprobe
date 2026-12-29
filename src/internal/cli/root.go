// Package cli is the unprobe command tree.
package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/spf13/cobra"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/quenchworks/unprobe/src/internal/operator"
	"github.com/quenchworks/unprobe/src/internal/top"
	"github.com/quenchworks/unprobe/src/internal/widen"
)

// Version is stamped at build time with -ldflags "-X github.com/quenchworks/unprobe/src/internal/cli.Version=...".
var Version = "dev"

var errInvalidTopFlags = errors.New("--limit must be positive")

// Execute runs the command tree and returns the process exit code: 0 ok, 1 runtime error, 2 usage.
func Execute(ctx context.Context) int {
	root := &cobra.Command{
		Use:           "unprobe",
		Short:         "Find Kubernetes containers that their own liveness probe keeps restarting",
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			lvl, _ := cmd.Flags().GetString("log-level")
			var l slog.Level
			if err := l.UnmarshalText([]byte(lvl)); err != nil {
				return usageError{fmt.Errorf("--log-level: %w", err)}
			}
			slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: l})))
			return nil
		},
	}
	root.PersistentFlags().String("log-level", env("LOG_LEVEL", "info"), "debug, info, warn or error")
	root.AddCommand(topCmd(), operatorCmd(), &cobra.Command{
		Use: "version", Short: "Print the version", Args: cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) { fmt.Fprintln(cmd.OutOrStdout(), Version) },
	})
	if err := root.ExecuteContext(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		if _, ok := err.(usageError); ok {
			return 2
		}
		return 1
	}
	return 0
}

type usageError struct{ error }

func capFlags(c *cobra.Command, caps *widen.Caps) {
	c.Flags().DurationVar(&caps.Timeout, "max-timeout", 30*time.Second, "largest timeoutSeconds to suggest or set")
	c.Flags().DurationVar(&caps.Startup, "max-startup", 10*time.Minute, "longest a startupProbe may wait")
}

func topCmd() *cobra.Command {
	var (
		namespace string
		n         int
		caps      widen.Caps
	)
	c := &cobra.Command{
		Use:   "top",
		Short: "List containers killed by a liveness or startup probe, with the cause; no install needed",
		Long: "top reads the cluster's pods and the kubelet's events about them, and prints every container that a\n" +
			"liveness or startup probe killed, newest first: how often, why, and what would help. Events are kept\n" +
			"for an hour by default, so older kills are not seen. It needs list on pods and events.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if n <= 0 {
				return usageError{errInvalidTopFlags}
			}
			rc, err := restConfig()
			if err != nil {
				return err
			}
			kube, err := kubernetes.NewForConfig(rc)
			if err != nil {
				return err
			}
			return top.Run(cmd.Context(), kube, namespace, n, caps, cmd.OutOrStdout())
		},
	}
	c.Flags().StringVarP(&namespace, "namespace", "n", "", "only this namespace (default all)")
	c.Flags().IntVar(&n, "limit", 20, "rows to print")
	capFlags(c, &caps)
	return c
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// restConfig uses the in-cluster service account, or KUBECONFIG / ~/.kube/config outside a cluster.
func restConfig() (*rest.Config, error) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		cfg, err = clientcmd.NewNonInteractiveDeferredLoadingClientConfig(clientcmd.NewDefaultClientConfigLoadingRules(), nil).ClientConfig()
		if err != nil {
			return nil, fmt.Errorf("kubernetes config: %w", err)
		}
	}
	cfg.UserAgent = "unprobe/" + Version
	return cfg, nil
}

func operatorCmd() *cobra.Command {
	var cfg operator.Config
	cmd := &cobra.Command{
		Use:   "operator",
		Short: "Keep a ProbeReport per workload whose probes killed a container",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cfg.Interval <= 0 {
				return usageError{fmt.Errorf("--interval must be positive, got %s", cfg.Interval)}
			}
			rc, err := restConfig()
			if err != nil {
				return err
			}
			kube, err := kubernetes.NewForConfig(rc)
			if err != nil {
				return err
			}
			dyn, err := dynamic.NewForConfig(rc)
			if err != nil {
				return err
			}
			slog.Info("operator starting", "version", Version, "interval", cfg.Interval, "widen", cfg.Widen)
			return operator.Run(cmd.Context(), cfg, kube, dyn)
		},
	}
	cmd.Flags().DurationVar(&cfg.Interval, "interval", 30*time.Second, "how often to read pods and events")
	cmd.Flags().DurationVar(&cfg.Keep, "keep", time.Hour, "how long a kill counts after it happened")
	cmd.Flags().BoolVar(&cfg.Widen, "widen", true, "patch workloads annotated widen=true; false only proposes")
	capFlags(cmd, &cfg.Caps)
	return cmd
}
