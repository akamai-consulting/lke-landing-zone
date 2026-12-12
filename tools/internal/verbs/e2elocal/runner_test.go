package e2elocal

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

// fakeExec records invocations and lets a test script each step's behaviour by
// the step's first non-llz word, writing to the GitHub files the runner set.
type fakeExec struct {
	calls []Invocation
	// script maps a substring of the joined argv to a behaviour.
	script map[string]func(inv Invocation) (string, error)
}

func (f *fakeExec) exec(_ context.Context, inv Invocation) (string, error) {
	f.calls = append(f.calls, inv)
	joined := strings.Join(inv.Argv, " ")
	for k, fn := range f.script {
		if strings.Contains(joined, k) {
			return fn(inv)
		}
	}
	return "", nil
}

func (f *fakeExec) ran(sub string) bool {
	for _, c := range f.calls {
		if strings.Contains(strings.Join(c.Argv, " "), sub) {
			return true
		}
	}
	return false
}

func envOf(inv Invocation, key string) string {
	for _, kv := range inv.Env {
		if k, v, ok := strings.Cut(kv, "="); ok && k == key {
			return v
		}
	}
	return ""
}

func appendTo(path, line string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(line + "\n")
	return err
}

func newRunner(t *testing.T, f *fakeExec) *Runner {
	t.Helper()
	return &Runner{Exec: f.exec, Out: &bytes.Buffer{}, LLZ: "/bin/llz-self",
		InstanceDir: t.TempDir(), RunDir: t.TempDir(), Env: map[string]string{"BASE": "b"}}
}

func TestRunnerHandsGitHubEnvAndOutputsToLaterSteps(t *testing.T) {
	f := &fakeExec{script: map[string]func(Invocation) (string, error){
		"produce": func(inv Invocation) (string, error) {
			if err := appendTo(envOf(inv, "GITHUB_ENV"), "TF_ENCRYPTION<<EOF\nline1\nline2\nEOF"); err != nil {
				return "", err
			}
			return "", appendTo(envOf(inv, "GITHUB_OUTPUT"), "cluster_id=42")
		},
		"capture": func(Invocation) (string, error) { return "  net-a\n", nil },
	}}
	r := newRunner(t, f)
	err := r.Run(context.Background(), []Step{
		{Name: "p", Argv: []string{"llz", "produce"}, Outputs: map[string]string{"cluster_id": "CLUSTER_ID"}},
		{Name: "c", Argv: []string{"tool", "capture"}, CaptureStdout: "NET"},
		{Name: "consume", Argv: []string{"llz", "consume", "--id", "${CLUSTER_ID}", "--net", "${NET}"},
			Env: map[string]string{"EXTRA": "${BASE}-x"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	last := f.calls[len(f.calls)-1]
	if got := strings.Join(last.Argv, " "); got != "/bin/llz-self consume --id 42 --net net-a" {
		t.Errorf("argv = %q", got)
	}
	if envOf(last, "TF_ENCRYPTION") != "line1\nline2" {
		t.Errorf("GITHUB_ENV heredoc did not reach the next step: %q", envOf(last, "TF_ENCRYPTION"))
	}
	if envOf(last, "EXTRA") != "b-x" {
		t.Errorf("step Env not expanded: %q", envOf(last, "EXTRA"))
	}
	if envOf(f.calls[0], "GITHUB_ENV") == envOf(last, "GITHUB_ENV") {
		t.Error("steps must get fresh GITHUB_ENV files")
	}
}

func TestRunnerAfterFailureRunsOnlyAlwaysStepsAndTearsDown(t *testing.T) {
	f := &fakeExec{script: map[string]func(Invocation) (string, error){
		"boom": func(Invocation) (string, error) { return "", errors.New("exit 1") },
	}}
	r := newRunner(t, f)
	err := r.Run(context.Background(), []Step{
		{Name: "create", Phase: PhaseProvision, Argv: []string{"tofu", "apply"}, Mutates: true},
		{Name: "fails", Phase: PhaseProvision, Argv: []string{"x", "boom"}},
		{Name: "skipped", Phase: PhaseProvision, Argv: []string{"x", "should-not-run"}},
		{Name: "diagnose", Phase: PhaseBootstrap, Argv: []string{"x", "diagnose"}, Always: true, When: failed},
		{Name: "destroy", Phase: PhaseTeardown, Argv: []string{"x", "destroy"}, Always: true},
	})
	if err == nil || !strings.Contains(err.Error(), "fails") {
		t.Fatalf("err = %v", err)
	}
	if f.ran("should-not-run") {
		t.Error("a non-Always step ran after a failure")
	}
	if !f.ran("diagnose") || !f.ran("destroy") {
		t.Error("Always steps (diagnostics, teardown) must run after a failure")
	}
	if !r.FailedIn(PhaseProvision) || r.FailedIn(PhaseTeardown) || !r.TornDown() {
		t.Errorf("phase bookkeeping wrong: prov=%v td=%v torn=%v", r.FailedIn(PhaseProvision), r.FailedIn(PhaseTeardown), r.TornDown())
	}
}

func TestRunnerSkipsTeardownWhenNothingWasCreated(t *testing.T) {
	f := &fakeExec{script: map[string]func(Invocation) (string, error){
		"boom": func(Invocation) (string, error) { return "", errors.New("exit 1") },
	}}
	r := newRunner(t, f)
	_ = r.Run(context.Background(), []Step{
		{Name: "copier", Phase: PhaseInstantiate, Argv: []string{"x", "boom"}},
		{Name: "destroy", Phase: PhaseTeardown, Argv: []string{"x", "destroy"}, Always: true},
	})
	if f.ran("destroy") || r.Mutated() {
		t.Error("teardown ran although no Mutates step started")
	}
}

func TestRunnerKeepSkipsTeardownButRecordsItIsOwed(t *testing.T) {
	f := &fakeExec{}
	r := newRunner(t, f)
	r.Keep = true
	if err := r.Run(context.Background(), []Step{
		{Name: "create", Phase: PhaseProvision, Argv: []string{"x", "apply"}, Mutates: true},
		{Name: "destroy", Phase: PhaseTeardown, Argv: []string{"x", "destroy"}, Always: true},
	}); err != nil {
		t.Fatal(err)
	}
	if f.ran("destroy") || !r.Mutated() || r.TornDown() {
		t.Errorf("keep: ran destroy=%v mutated=%v torn=%v", f.ran("destroy"), r.Mutated(), r.TornDown())
	}
	if !strings.Contains(r.Out.(*bytes.Buffer).String(), "billing") {
		t.Error("keeping resources must say they are still billing")
	}
}

func TestRunnerTeardownUsesItsOwnContext(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	var tdCtxErr error
	f := &fakeExec{}
	r := newRunner(t, f)
	r.TeardownCtx = context.Background()
	r.Exec = func(ctx context.Context, inv Invocation) (string, error) {
		if strings.Contains(strings.Join(inv.Argv, " "), "destroy") {
			tdCtxErr = ctx.Err()
		}
		return "", ctx.Err()
	}
	_ = r.Run(cancelled, []Step{
		{Name: "create", Phase: PhaseProvision, Argv: []string{"x", "apply"}, Mutates: true},
		{Name: "destroy", Phase: PhaseTeardown, Argv: []string{"x", "destroy"}, Always: true},
	})
	if tdCtxErr != nil {
		t.Fatalf("teardown ran under the interrupted context: %v", tdCtxErr)
	}
}

func TestRunnerContinueOnErrorAndOkVar(t *testing.T) {
	f := &fakeExec{script: map[string]func(Invocation) (string, error){
		"boom": func(Invocation) (string, error) { return "", errors.New("exit 1") },
	}}
	r := newRunner(t, f)
	err := r.Run(context.Background(), []Step{
		{Name: "soft", Argv: []string{"x", "boom"}, ContinueOnError: true},
		{Name: "probe", Argv: []string{"kubectl", "boom"}, OkVar: "PRESENT"},
		{Name: "gated", Argv: []string{"x", "gated"}, When: envIs("PRESENT", "true")},
		{Name: "after", Argv: []string{"x", "after"}},
	})
	if err != nil {
		t.Fatalf("neither continue-on-error nor an OkVar probe may fail the run: %v", err)
	}
	if r.Env["PRESENT"] != "false" || f.ran("gated") || !f.ran("after") {
		t.Errorf("PRESENT=%q gated=%v after=%v", r.Env["PRESENT"], f.ran("gated"), f.ran("after"))
	}
}

func TestRunnerReadsHandoffsFromAFailedStep(t *testing.T) {
	f := &fakeExec{script: map[string]func(Invocation) (string, error){
		"configure": func(inv Invocation) (string, error) {
			_ = appendTo(envOf(inv, "GITHUB_ENV"), "OPENBAO_ROOT_TOKEN=root")
			return "", errors.New("exit 1")
		},
	}}
	r := newRunner(t, f)
	_ = r.Run(context.Background(), []Step{
		{Name: "configure", Argv: []string{"x", "configure"}},
		{Name: "revoke", Argv: []string{"x", "revoke"}, Always: true, When: envSet("OPENBAO_ROOT_TOKEN")},
	})
	if !f.ran("revoke") {
		t.Error("an Always step must see what a failed step put in GITHUB_ENV (root-token revoke)")
	}
}

func TestRunnerInProcessStep(t *testing.T) {
	r := newRunner(t, &fakeExec{})
	r.Env["BOOTSTRAP_ERRORS"] = "true"
	err := r.Run(context.Background(), []Step{{Name: "errors", Func: noBootstrapErrors}})
	if err == nil {
		t.Fatal("BOOTSTRAP_ERRORS=true must fail the run")
	}
	r2 := newRunner(t, &fakeExec{})
	if err := r2.Run(context.Background(), []Step{{Name: "seed", Func: seedEscapeHatch}}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(r2.InstanceDir + "/kubernetes-custom/namespaces/llz-e2e-custom/configmap.yaml")
	if err != nil || !strings.Contains(string(b), "name: llz-e2e-escape-hatch") {
		t.Fatalf("escape hatch not written: %v", err)
	}
}
