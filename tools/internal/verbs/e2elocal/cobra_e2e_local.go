package e2elocal

// cobra_e2e_local.go — flag wiring and help text, nothing else.

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/akamai-consulting/lke-landing-zone/tools/internal/shared/cliopts"
)

// Cmd is `llz ci e2e-local`.
func Cmd() *cobra.Command {
	var o Options
	var lane, sha string
	c := &cobra.Command{
		Use:   "e2e-local",
		Short: "run the release e2e from this machine (no GitHub Actions runner)",
		Long: "Replays release-e2e from a laptop: instantiate the template at a pushed commit,\n" +
			"provision VPC + LKE-E cluster + object storage + databases with OpenTofu, prove a\n" +
			"re-plan is a no-op, and destroy — and with --lane platform, bootstrap OpenBao/APL,\n" +
			"converge and run the assert suite in between.\n\n" +
			"It checks EVERY credential, tool and precondition first, and if anything is\n" +
			"missing prints each gap with its next step and creates nothing. Tokens are probed\n" +
			"the way `llz doctor` probes them, so a dead or under-scoped one stops the run too.\n" +
			"Credentials are read from the environment, then from the template checkout's\n" +
			".llz/secrets.env and .llz/vars.env — the files `llz tokens` writes.\n\n" +
			"Without --yes it stops after the preflight and prints the plan. Once anything is\n" +
			"created, teardown runs even if a step fails or you press Ctrl-C once; press it\n" +
			"twice to abort, then run --teardown-only.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			l, err := ParseLane(lane)
			if err != nil {
				return err
			}
			o.Lane = l
			o.Yes, o.DryRun = cliopts.Global.Yes, cliopts.Global.DryRun
			root, err := gitOut("rev-parse", "--show-toplevel")
			if err != nil {
				return fmt.Errorf("run this from the template checkout: %w", err)
			}
			o.TemplateRoot = root
			if o.SHA, err = gitOut("-C", root, "rev-parse", sha+"^{commit}"); err != nil {
				return fmt.Errorf("--sha %q: %w", sha, err)
			}
			o.Branch, _ = gitOut("-C", root, "rev-parse", "--abbrev-ref", "HEAD")
			status, _ := gitOut("-C", root, "status", "--porcelain", "--untracked-files=no")
			o.Dirty = status != ""
			self, err := os.Executable()
			if err != nil {
				return err
			}
			ctx, teardownCtx := interruptContexts(cmd.Context(), cmd.ErrOrStderr())
			return Run(ctx, o, Env{
				Out: cmd.OutOrStdout(), Ambient: os.Environ(), Getenv: os.Getenv, LLZ: self,
				Preflight:   PreflightDeps{LookPath: exec.LookPath, HTTP: NetHTTP, Probe: DoctorProbe},
				Exec:        OSExec,
				TeardownCtx: teardownCtx,
			})
		},
	}
	f := c.Flags()
	f.StringVar(&lane, "lane", string(LaneInfra), "infra (substrate only) or platform (adds the OpenBao/APL bootstrap and assert suite)")
	// NOT "e2e": that is the GitHub e2e's env, and both read the same state bucket
	// from .llz/vars.env. Sharing the name would share state keys, so a local
	// teardown could destroy the warm GitHub cluster (release-e2e-warm.yml).
	f.StringVar(&o.Env, "env", defaultEnv, "deployment name; also the state-key prefix and resource label")
	f.StringVar(&o.Region, "region", "us-ord", "Linode region")
	f.StringVar(&o.ObjCluster, "obj-cluster", "us-ord-1", "Object Storage cluster")
	f.StringVar(&o.K8sVersion, "k8s-version", "", "LKE version (default: the compiled default)")
	f.StringVar(&sha, "sha", "HEAD", "template commit to test; must be pushed to github.com")
	f.StringVar(&o.RunDir, "run-dir", "", "run directory (default <template>/.llz/e2e-local/<env>)")
	f.BoolVar(&o.CheckOnly, "check", false, "run the preflight only")
	f.BoolVar(&o.Keep, "keep", false, "skip teardown and leave the resources running (billing) for debugging")
	f.BoolVar(&o.DestroyData, "destroy-data", false, "also destroy the object-storage and databases roots (the GitHub e2e keeps them)")
	f.BoolVar(&o.TeardownOnly, "teardown-only", false, "destroy what a previous run in --run-dir left")
	return c
}

func gitOut(args ...string) (string, error) {
	out, err := exec.Command("git", args...).Output()
	return strings.TrimSpace(string(out)), err
}

// interruptContexts returns the run's context, cancelled by the first
// SIGINT/SIGTERM, and teardown's, cancelled only by the second.
func interruptContexts(parent context.Context, w interface{ Write([]byte) (int, error) }) (context.Context, context.Context) {
	if parent == nil {
		parent = context.Background()
	}
	run, cancelRun := context.WithCancel(parent)
	td, cancelTD := context.WithCancel(context.WithoutCancel(parent))
	ch := make(chan os.Signal, 2)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-ch
		fmt.Fprintln(w, "\ninterrupted: stopping, then tearing down anything created. Interrupt again to abort teardown.")
		cancelRun()
		<-ch
		fmt.Fprintln(w, "\nteardown aborted: resources may still exist. Run with --teardown-only.")
		cancelTD()
	}()
	return run, td
}
