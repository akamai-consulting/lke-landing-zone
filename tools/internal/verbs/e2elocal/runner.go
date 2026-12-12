package e2elocal

// runner.go — execute a Plan with a runner's semantics, on a laptop.
//
// THREE RULES, all from GitHub Actions, all load-bearing:
//
//  1. After a step fails, only Always steps run (`if: always()`). Everything
//     else is skipped, and the run's verdict is failure.
//  2. Each step gets FRESH GITHUB_ENV / GITHUB_OUTPUT / GITHUB_STEP_SUMMARY
//     files, and what it writes there is read back: GITHUB_ENV entries become
//     run variables for every later step; GITHUB_OUTPUT keys a step declares
//     become named run variables. Without the files the llz verbs' handoffs are
//     silent no-ops (ghaout.Append), which is the bug this rule prevents.
//  3. TEARDOWN IS OWED ONCE ANYTHING WAS CREATED. The first step marked
//     Mutates that starts makes the teardown phase mandatory, whatever happens
//     after — failure, or the operator's Ctrl-C (the cobra layer runs teardown
//     on a context that the first interrupt does not cancel). The only way out
//     is Keep, which prints how to tear down later.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Invocation is one process to start.
type Invocation struct {
	Argv []string
	// PipeTo, when set, is started with Argv's stdout as its stdin; the
	// invocation fails if either process does.
	PipeTo []string
	Dir    string
	Env    []string
	// Capture returns stdout instead of streaming it.
	Capture bool
}

// ExecFunc runs an Invocation. Captured stdout is returned when Capture is
// set; otherwise output streams to the operator's terminal.
type ExecFunc func(ctx context.Context, inv Invocation) (stdout string, err error)

// Runner executes steps in order.
type Runner struct {
	Exec ExecFunc
	Out  io.Writer
	// LLZ is the absolute path of the binary that `llz` in an argv means —
	// this one, so a run tests the tree it was built from.
	LLZ string
	// InstanceDir is the instantiated instance; step Dirs are relative to it.
	InstanceDir string
	// RunDir holds the per-step GitHub files and the collected summary.
	RunDir string
	// Env is the full environment every step starts from. Steps add to it.
	Env map[string]string
	// Keep skips teardown.
	Keep bool
	// TeardownCtx, if set, is the context teardown steps run under, so an
	// interrupt that cancelled the main context still lets the destroy run.
	TeardownCtx context.Context

	failed       bool
	mutated      bool
	tornDown     bool
	failedPhases map[Phase]bool
	seq          int
}

// FailedIn reports whether a step of phase p failed the run.
func (r *Runner) FailedIn(p Phase) bool { return r.failedPhases[p] }

// TornDown reports whether a teardown phase ran (it may still have failed).
func (r *Runner) TornDown() bool { return r.tornDown }

// runView is the read-only face of a Runner that step conditions see.
type runView struct{ r *Runner }

func (v runView) Get(n string) string     { return v.r.Env[n] }
func (v runView) Failed() bool            { return v.r.failed }
func (v runView) InstanceDir() string     { return v.r.InstanceDir }
func (r *Runner) view() RunView           { return runView{r} }
func (r *Runner) logf(f string, a ...any) { fmt.Fprintf(r.Out, f, a...) }

// MarkMutated declares that cloud resources may already exist, so teardown is
// owed from the first step. `--teardown-only` uses it.
func (r *Runner) MarkMutated() { r.mutated = true }

// Mutated reports whether teardown was owed.
func (r *Runner) Mutated() bool { return r.mutated }

// Run executes steps and returns every failure, joined.
func (r *Runner) Run(ctx context.Context, steps []Step) error {
	var errs []error
	keepNoticed := false
	for _, st := range steps {
		stepCtx := ctx
		if st.Phase == PhaseTeardown {
			if !r.mutated {
				continue
			}
			if r.Keep {
				if !keepNoticed {
					keepNoticed = true
					r.logf("\n==> teardown SKIPPED (--keep). The resources are still running and billing.\n")
				}
				continue
			}
			if r.TeardownCtx != nil {
				stepCtx = r.TeardownCtx
			}
			r.tornDown = true
		}
		if r.failed && !st.Always {
			r.logf("--- skip (an earlier step failed): %s\n", st.Name)
			continue
		}
		if st.When != nil && !st.When(r.view()) {
			r.logf("--- skip (condition not met): %s\n", st.Name)
			continue
		}
		if st.Mutates {
			r.mutated = true
		}
		err := r.runStep(stepCtx, st)
		switch {
		case err == nil:
		case st.ContinueOnError:
			r.logf("!!! %s failed, continuing (continue-on-error): %v\n", st.Name, err)
		default:
			r.logf("!!! %s FAILED: %v\n", st.Name, err)
			r.failed = true
			if r.failedPhases == nil {
				r.failedPhases = map[Phase]bool{}
			}
			r.failedPhases[st.Phase] = true
			errs = append(errs, fmt.Errorf("[%s] %s: %w", st.Phase, st.Name, err))
		}
	}
	return errors.Join(errs...)
}

func (r *Runner) expand(s string) string {
	return os.Expand(s, func(k string) string { return r.Env[k] })
}

func (r *Runner) resolveArgv(argv []string) []string {
	out := make([]string, len(argv))
	for i, a := range argv {
		out[i] = r.expand(a)
	}
	if len(out) > 0 && out[0] == "llz" && r.LLZ != "" {
		out[0] = r.LLZ
	}
	return out
}

func (r *Runner) runStep(ctx context.Context, st Step) error {
	r.seq++
	r.logf("\n==> [%s] %s\n", st.Phase, st.Name)
	if st.Func != nil {
		return st.Func(r.view())
	}
	stepDir := filepath.Join(r.RunDir, "steps", fmt.Sprintf("%03d", r.seq))
	if err := os.MkdirAll(stepDir, 0o700); err != nil {
		return err
	}
	files := map[string]string{
		"GITHUB_ENV":          filepath.Join(stepDir, "env"),
		"GITHUB_OUTPUT":       filepath.Join(stepDir, "output"),
		"GITHUB_STEP_SUMMARY": filepath.Join(stepDir, "summary.md"),
	}
	for _, p := range files {
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			return err
		}
	}
	env := map[string]string{}
	for k, v := range r.Env {
		env[k] = v
	}
	for k, v := range st.Env {
		env[k] = r.expand(v)
	}
	for k, v := range files {
		env[k] = v
	}
	inv := Invocation{
		Argv:    r.resolveArgv(st.Argv),
		Dir:     filepath.Join(r.InstanceDir, st.Dir),
		Env:     environ(env),
		Capture: st.CaptureStdout != "",
	}
	if len(st.PipeTo) > 0 {
		inv.PipeTo = r.resolveArgv(st.PipeTo)
	}
	shown := argvString(inv.Argv)
	if inv.PipeTo != nil {
		shown += " | " + argvString(inv.PipeTo)
	}
	r.logf("    $ %s\n", shown)
	out, err := r.Exec(ctx, inv)

	// Read the handoffs even on failure: a failing step may still have set
	// what an Always step after it needs (BOOTSTRAP_ERRORS, OPENBAO_ROOT_TOKEN).
	if herr := r.collect(st, files); herr != nil && err == nil {
		err = herr
	}
	if st.CaptureStdout != "" {
		r.Env[st.CaptureStdout] = strings.TrimSpace(out)
	}
	if st.OkVar != "" {
		r.Env[st.OkVar] = fmt.Sprintf("%t", err == nil)
		return nil
	}
	return err
}

func (r *Runner) collect(st Step, files map[string]string) error {
	setEnv, err := ReadEnvFile(files["GITHUB_ENV"])
	if err != nil {
		return fmt.Errorf("reading the step's GITHUB_ENV: %w", err)
	}
	for k, v := range setEnv {
		r.Env[k] = v
	}
	outs, err := ReadEnvFile(files["GITHUB_OUTPUT"])
	if err != nil {
		return fmt.Errorf("reading the step's GITHUB_OUTPUT: %w", err)
	}
	for key, varName := range st.Outputs {
		r.Env[varName] = outs[key]
	}
	if b, err := os.ReadFile(files["GITHUB_STEP_SUMMARY"]); err == nil && len(b) > 0 {
		// Best-effort: a lost summary must not fail the step, but it is said
		// out loud — a silently short summary.md reads as a step that wrote none.
		path := filepath.Join(r.RunDir, "summary.md")
		f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err == nil {
			_, werr := fmt.Fprintf(f, "\n## %s\n\n%s\n", st.Name, b)
			err = errors.Join(werr, f.Close())
		}
		if err != nil {
			r.logf("warning: %s: step summary not saved to %s: %v\n", st.Name, path, err)
		}
	}
	return nil
}

func environ(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}
