package e2elocal

// driver.go — one run, end to end: preflight, plan, execute, account for what
// was left behind.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/akamai-consulting/lke-landing-zone/tools/internal/shared/envreq"
)

// Options are the command's flags.
type Options struct {
	Config
	// RunDir overrides the run directory (default <template>/.llz/e2e-local/<env>).
	RunDir string
	// Yes authorises creating cloud resources; without it the run stops after
	// the preflight and shows the plan.
	Yes bool
	// DryRun prints the plan and stops.
	DryRun bool
	// CheckOnly runs the preflight and stops.
	CheckOnly bool
	// Keep skips teardown.
	Keep bool
	// TeardownOnly destroys what a previous run left.
	TeardownOnly bool
	// Branch and Dirty describe the template checkout.
	Branch string
	Dirty  bool
}

// Env is the driver's view of the world.
type Env struct {
	Out       io.Writer
	Ambient   []string
	Getenv    func(string) string
	LLZ       string
	Preflight PreflightDeps
	Exec      ExecFunc
	// TeardownCtx outlives an interrupt of the main context.
	TeardownCtx context.Context
}

// owedMarker, present in a run directory, means resources from that run may
// still exist. A new run refuses to start over it.
const owedMarker = "OWED"

func (o Options) runDir() string {
	if o.RunDir != "" {
		return o.RunDir
	}
	return filepath.Join(o.TemplateRoot, ".llz", "e2e-local", o.Config.withDefaults().Env)
}

// Run executes one invocation of `llz ci e2e-local`.
func Run(ctx context.Context, o Options, e Env) error {
	o.Config = o.Config.withDefaults()
	// The same files `llz tokens` writes and `llz doctor` reads; the
	// environment wins, so one value can be overridden without editing them.
	secrets, vars := envreq.LoadEnvFilesIn(o.TemplateRoot)
	get := func(k string) string {
		if v := e.Getenv(k); v != "" {
			return v
		}
		if v := secrets[k]; v != "" {
			return v
		}
		return vars[k]
	}
	if o.InstanceRepo == "" {
		o.InstanceRepo = get("E2E_INSTANCE_REPO")
	}
	if o.AllowAPLChartMajorDrift == "" {
		o.AllowAPLChartMajorDrift = get("LLZ_ALLOW_APL_CHART_MAJOR_DRIFT")
	}

	var pre PreflightResult
	if o.TeardownOnly {
		// Nothing new is fetched or pushed; only what the destroy needs.
		pre.Tools = MissingTools(o.Lane, e.Preflight.LookPath)
		pre.Missing, pre.Optional = Check(o.Lane, get)
	} else {
		pre = Preflight(ctx, o.Config, get, o.Branch, o.Dirty, e.Preflight)
	}
	for _, w := range pre.Warnings {
		fmt.Fprintf(e.Out, "warning: %s\n", w)
	}
	Report(e.Out, o.Lane, filepath.Join(o.TemplateRoot, ".llz"), pre.Tools, pre.Missing, pre.Optional, pre.Problems)
	if !pre.OK() {
		return errors.New("preflight failed: fix the items above (nothing was created)")
	}
	fmt.Fprintf(e.Out, "preflight OK: %s lane, env %q, commit %s\n", o.Lane, o.Env, short(o.SHA))
	if o.CheckOnly {
		return nil
	}

	steps := Plan(o.Config)
	if o.TeardownOnly {
		steps = Teardown(o.Config)
	}
	if o.DryRun || !o.Yes {
		printPlan(e.Out, o, steps)
		if !o.Yes && !o.DryRun {
			return fmt.Errorf("not started: this creates real Linode resources%s. Re-run with --yes (make ci-local-e2e YES=1)",
				map[bool]string{true: " and pushes to " + o.InstanceRepo, false: ""}[o.Lane == LanePlatform])
		}
		return nil
	}

	l := Layout{RunDir: o.runDir()}
	marker := filepath.Join(l.RunDir, owedMarker)
	if _, err := os.Stat(marker); err == nil && !o.TeardownOnly {
		return fmt.Errorf("a previous run in %s may have left resources running (see %s).\n"+
			"Tear them down first:  make ci-local-e2e LANE=%s ARGS=--teardown-only YES=1\n"+
			"or, if you destroyed them yourself, delete that file", l.RunDir, marker, o.Lane)
	}
	if o.TeardownOnly {
		if _, err := os.Stat(l.InstanceDir()); err != nil {
			return fmt.Errorf("--teardown-only needs the instance a previous run created at %s: %w", l.InstanceDir(), err)
		}
	} else {
		if err := os.RemoveAll(l.RunDir); err != nil {
			return err
		}
	}
	if err := l.Prepare(); err != nil {
		return err
	}
	env, err := BaseEnv(o.Config, l, e.Ambient, get, e.LLZ)
	if err != nil {
		return err
	}
	r := &Runner{
		Exec: e.Exec, Out: e.Out, LLZ: e.LLZ,
		InstanceDir: l.InstanceDir(), RunDir: l.RunDir,
		Env: env, Keep: o.Keep, TeardownCtx: e.TeardownCtx,
	}
	if o.TeardownOnly {
		r.MarkMutated()
	}
	runErr := r.Run(ctx, steps)

	owed := r.Mutated() && (o.Keep || !r.TornDown() || r.FailedIn(PhaseTeardown))
	if owed {
		_ = os.WriteFile(marker, []byte("resources from this run may still exist; run with --teardown-only\n"), 0o600)
	} else {
		_ = os.Remove(marker)
	}
	summarize(e.Out, o, l, r, runErr, owed)
	return runErr
}

func printPlan(w io.Writer, o Options, steps []Step) {
	fmt.Fprintf(w, "\nPlan (%s lane, %d steps):\n", o.Lane, len(steps))
	phase := Phase("")
	for _, st := range steps {
		if st.Phase != phase {
			phase = st.Phase
			fmt.Fprintf(w, "\n  [%s]\n", phase)
		}
		cmd := "(in-process)"
		if st.Func == nil {
			cmd = argvString(st.Argv)
			if st.PipeTo != nil {
				cmd += " | " + argvString(st.PipeTo)
			}
		}
		var tags []string
		if st.When != nil {
			tags = append(tags, "conditional")
		}
		if st.Mutates {
			tags = append(tags, "creates resources")
		}
		if st.ContinueOnError {
			tags = append(tags, "may fail")
		}
		t := ""
		if len(tags) > 0 {
			t = "  {" + strings.Join(tags, ", ") + "}"
		}
		fmt.Fprintf(w, "    - %s%s\n        %s\n", st.Name, t, cmd)
	}
	fmt.Fprintf(w, "\nNot replayed from the GitHub e2e:\n")
	for _, s := range Omitted(o.Lane) {
		fmt.Fprintf(w, "  - %s\n", s)
	}
	if !o.DestroyData {
		fmt.Fprintf(w, "\nTeardown destroys the cluster and VPC and empties the data buckets; the buckets and\n"+
			"databases themselves are KEPT, as the GitHub e2e keeps them. Add --destroy-data to remove them too.\n")
	}
}

func summarize(w io.Writer, o Options, l Layout, r *Runner, runErr error, owed bool) {
	verdict := "PASSED"
	if runErr != nil {
		verdict = "FAILED"
	}
	fmt.Fprintf(w, "\n==== e2e-local %s (%s lane, env %q, commit %s)\n", verdict, o.Lane, o.Env, short(o.SHA))
	fmt.Fprintf(w, "     run directory: %s\n", l.RunDir)
	if _, err := os.Stat(filepath.Join(l.RunDir, "summary.md")); err == nil {
		fmt.Fprintf(w, "     step summaries: %s\n", filepath.Join(l.RunDir, "summary.md"))
	}
	if owed {
		fmt.Fprintf(w, "\n     RESOURCES MAY STILL BE RUNNING AND BILLING.\n"+
			"     Tear down: make ci-local-e2e LANE=%s ARGS=--teardown-only YES=1\n", o.Lane)
	} else if r.Mutated() && !o.DestroyData {
		fmt.Fprintf(w, "     kept by design: the %s buckets (emptied) and databases. --destroy-data removes them.\n", o.Env)
	}
}
