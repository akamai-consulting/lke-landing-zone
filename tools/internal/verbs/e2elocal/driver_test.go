package e2elocal

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akamai-consulting/lke-landing-zone/tools/internal/shared/envreq"
	"github.com/akamai-consulting/lke-landing-zone/tools/internal/shared/tokenprobe"
)

var fullCreds = map[string]string{
	"LINODE_API_TOKEN": "lin", "TF_STATE_BUCKET": "b", "TF_STATE_ENDPOINT": "https://us-ord-1.linodeobjects.com",
	"TF_STATE_ACCESS_KEY": "ak", "TF_STATE_SECRET_KEY": "sk", "TF_STATE_ENCRYPTION_PASSPHRASE": "abcdefghijklmnop0123",
	"E2E_INSTANCE_REPO": "o/r", "E2E_DISPATCH_TOKEN": "push", "APL_VALUES_REPO_TOKEN": "apl", "OPENBAO_SECRETS_WRITE_TOKEN": "bao",
}

func allTools(string) (string, error) { return "/usr/bin/x", nil }

// okProbe says every credential works.
func okProbe([]envreq.Requirement, map[string]string, map[string]string, tokenprobe.CapContext) (map[string]tokenprobe.TokenValidity, map[string][]tokenprobe.CapabilityResult) {
	return nil, nil
}

func deps(look func(string) (string, error), h HTTPFunc) PreflightDeps {
	return PreflightDeps{LookPath: look, HTTP: h, Probe: okProbe}
}

// fakeHTTP answers the commit lookup and the GHCR token/manifest calls.
func fakeHTTP(commit, manifest int) HTTPFunc {
	return func(_ context.Context, method, url string, _ map[string]string) (int, []byte, error) {
		switch {
		case strings.Contains(url, "api.github.com"):
			return commit, nil, nil
		case strings.Contains(url, "ghcr.io/token"):
			return http.StatusOK, []byte(`{"token":"t"}`), nil
		case strings.Contains(url, "/manifests/"):
			if method != http.MethodHead {
				return 400, nil, nil
			}
			return manifest, nil, nil
		}
		return 500, nil, errors.New("unexpected " + url)
	}
}

func TestPreflightReportsEveryGapWithANextStep(t *testing.T) {
	get := func(k string) string { return "" }
	look := func(n string) (string, error) {
		if n == "copier" {
			return "", errors.New("nope")
		}
		return "/bin/" + n, nil
	}
	res := Preflight(context.Background(), Config{Lane: LanePlatform, SHA: testSHA}, get, "feat/x", true,
		deps(look, fakeHTTP(http.StatusNotFound, 200)))
	if res.OK() {
		t.Fatal("preflight passed with nothing set")
	}
	if len(res.Tools) != 1 || res.Tools[0].Name != "copier" {
		t.Errorf("tools = %v", res.Tools)
	}
	if len(res.Missing) != 10 {
		t.Errorf("missing = %d, want 10 (6 infra + 4 platform)", len(res.Missing))
	}
	if len(res.Problems) != 1 || !strings.Contains(res.Problems[0].Fix[0], "git push origin HEAD:refs/heads/feat/x") {
		t.Errorf("unpushed commit must say how to push this branch: %+v", res.Problems)
	}
	if len(res.Warnings) != 1 {
		t.Errorf("a dirty tree must warn that edits are not tested: %v", res.Warnings)
	}
	var out bytes.Buffer
	Report(&out, LanePlatform, "/r/.llz", res.Tools, res.Missing, res.Optional, res.Problems)
	s := out.String()
	for _, want := range []string{"Nothing has been created", "pipx install copier", "cloud.linode.com/profile/tokens",
		"openssl rand -base64 32", "/r/.llz", "make ci-local-e2e LANE=platform"} {
		if !strings.Contains(s, want) {
			t.Errorf("report lacks %q", want)
		}
	}
	// Each name is pasted into the file envreq reads it from.
	i := strings.Index(s, "# secrets.env")
	if i < 0 {
		t.Fatalf("no secrets.env block:\n%s", s)
	}
	sec, vars, _ := strings.Cut(s[i:], "# vars.env")
	if !strings.Contains(sec, "  LINODE_API_TOKEN=") || strings.Contains(sec, "TF_STATE_BUCKET=") ||
		!strings.Contains(vars, "  TF_STATE_BUCKET=") || !strings.Contains(vars, "  E2E_INSTANCE_REPO=") {
		t.Errorf("secrets and variables pasted into the wrong file:\n%s", s)
	}
	if strings.Contains(s, "GHCR_READ_TOKEN=") {
		t.Error("optional credentials must not be listed as blockers")
	}
}

func TestPreflightInfraLaneNeedsNoGitHubTokens(t *testing.T) {
	get := func(k string) string {
		if strings.HasPrefix(k, "LINODE") || strings.HasPrefix(k, "TF_STATE") {
			return fullCreds[k]
		}
		return ""
	}
	res := Preflight(context.Background(), Config{Lane: LaneInfra, SHA: testSHA}, get, "main", false,
		deps(allTools, fakeHTTP(200, 404)))
	if !res.OK() {
		t.Fatalf("infra lane blocked: %+v %+v %+v", res.Tools, res.Missing, res.Problems)
	}
}

func TestPreflightPlatformNeedsTheSignedImage(t *testing.T) {
	get := func(k string) string { return fullCreds[k] }
	res := Preflight(context.Background(), Config{Lane: LanePlatform, SHA: testSHA, InstanceRepo: "o/r"}, get, "feat/x", false,
		deps(allTools, fakeHTTP(200, http.StatusNotFound)))
	if res.OK() || len(res.Problems) != 1 || !strings.Contains(strings.Join(res.Problems[0].Fix, " "), "gh workflow run build-images.yml") {
		t.Fatalf("missing image must say how to build it: %+v", res.Problems)
	}
	res = Preflight(context.Background(), Config{Lane: LanePlatform, SHA: testSHA, InstanceRepo: "o/r"}, get, "feat/x", false,
		deps(allTools, fakeHTTP(200, 200)))
	if !res.OK() {
		t.Fatalf("all present but blocked: %+v", res.Problems)
	}
}

func TestPreflightRejectsBadPassphraseAndRepo(t *testing.T) {
	get := func(k string) string {
		if k == "TF_STATE_ENCRYPTION_PASSPHRASE" {
			return "short"
		}
		return fullCreds[k]
	}
	res := Preflight(context.Background(), Config{Lane: LanePlatform, SHA: testSHA, InstanceRepo: "https://github.com/o/r"}, get, "", false,
		deps(allTools, fakeHTTP(200, 200)))
	if len(res.Problems) != 2 {
		t.Fatalf("want passphrase + repo problems, got %+v", res.Problems)
	}
}

func driverEnv(t *testing.T, ex *fakeExec, creds map[string]string) (Env, *bytes.Buffer) {
	var out bytes.Buffer
	return Env{
		Out: &out, Ambient: []string{"PATH=/usr/bin", "GH_TOKEN=operators-own"},
		Getenv: func(k string) string { return creds[k] }, LLZ: "/opt/llz/bin/llz",
		Preflight: deps(allTools, fakeHTTP(200, 200)),
		Exec:      ex.exec,
	}, &out
}

func TestRunStartsNothingWhenCredentialsAreMissing(t *testing.T) {
	ex := &fakeExec{}
	e, _ := driverEnv(t, ex, map[string]string{})
	err := Run(context.Background(), Options{Config: Config{Lane: LaneInfra, SHA: testSHA, TemplateRoot: t.TempDir()}, Yes: true}, e)
	if err == nil || !strings.Contains(err.Error(), "nothing was created") {
		t.Fatalf("err = %v", err)
	}
	if len(ex.calls) != 0 {
		t.Fatalf("started %d processes with credentials missing", len(ex.calls))
	}
}

func TestRunWithoutYesOnlyShowsThePlan(t *testing.T) {
	ex := &fakeExec{}
	e, out := driverEnv(t, ex, fullCreds)
	err := Run(context.Background(), Options{Config: Config{Lane: LanePlatform, SHA: testSHA, TemplateRoot: t.TempDir()}}, e)
	if err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("err = %v", err)
	}
	if len(ex.calls) != 0 || !strings.Contains(out.String(), "Plan (platform lane") {
		t.Fatalf("calls=%d; output:\n%s", len(ex.calls), out.String())
	}
}

func TestRunEndToEndWithFakesAndTheOwedMarker(t *testing.T) {
	root := t.TempDir()
	ex := &fakeExec{script: map[string]func(Invocation) (string, error){
		"tf-destroy": func(Invocation) (string, error) { return "", errors.New("destroy failed") },
	}}
	e, out := driverEnv(t, ex, fullCreds)
	o := Options{Config: Config{Lane: LanePlatform, SHA: testSHA, TemplateRoot: root}, Yes: true}
	if err := Run(context.Background(), o, e); err == nil {
		t.Fatal("a failed destroy must fail the run")
	}
	runDir := filepath.Join(root, ".llz", "e2e-local", defaultEnv)
	if _, err := os.Stat(filepath.Join(runDir, owedMarker)); err != nil {
		t.Fatalf("a failed teardown must leave the OWED marker: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "--teardown-only") {
		t.Error("summary must say how to finish the teardown")
	}
	// Steps ran with the run's HOME, this binary first on PATH, and the bao
	// token as GH_TOKEN — never the operator's own.
	first := ex.calls[0]
	if envOf(first, "HOME") != filepath.Join(runDir, "home") || !strings.HasPrefix(envOf(first, "PATH"), "/opt/llz/bin:") ||
		envOf(first, "GH_TOKEN") != "bao" || envOf(first, "LINODE_TOKEN") != "lin" || envOf(first, "AWS_ACCESS_KEY_ID") != "ak" ||
		!strings.Contains(envOf(first, "TF_ENCRYPTION"), `key_provider "pbkdf2" "llz"`) {
		t.Errorf("base env wrong: HOME=%s PATH=%s GH_TOKEN=%s", envOf(first, "HOME"), envOf(first, "PATH"), envOf(first, "GH_TOKEN"))
	}
	// A new run refuses to start over resources that may still exist.
	ex2 := &fakeExec{}
	e2, _ := driverEnv(t, ex2, fullCreds)
	err := Run(context.Background(), o, e2)
	if err == nil || !strings.Contains(err.Error(), "--teardown-only") || len(ex2.calls) != 0 {
		t.Fatalf("second run over an OWED marker: err=%v calls=%d", err, len(ex2.calls))
	}
	// --teardown-only finishes the job and clears the marker.
	ex3 := &fakeExec{}
	e3, _ := driverEnv(t, ex3, fullCreds)
	o.TeardownOnly = true
	if err := Run(context.Background(), o, e3); err != nil {
		t.Fatalf("teardown-only: %v", err)
	}
	if _, err := os.Stat(filepath.Join(runDir, owedMarker)); !os.IsNotExist(err) {
		t.Error("a clean teardown must clear the OWED marker")
	}
	if ex3.ran("copier") || !ex3.ran("tf-destroy") {
		t.Error("--teardown-only must destroy and nothing else")
	}
}

// A set-but-dead token, and a required one denied a grant, block the run with
// the hint for that grant; an expiring token and an optional one's denial only
// warn. The probe sees each value under the file envreq keeps it in, and the
// platform lane's repo and env as its scope.
func TestPreflightProbesTheTokens(t *testing.T) {
	get := func(k string) string {
		if k == "GHCR_READ_TOKEN" {
			return "ghcr"
		}
		return fullCreds[k]
	}
	var gotSecrets, gotVars map[string]string
	var gotCC tokenprobe.CapContext
	var gotReqs []string
	d := deps(allTools, fakeHTTP(200, 200))
	d.Probe = func(reqs []envreq.Requirement, secrets, vars map[string]string, cc tokenprobe.CapContext) (map[string]tokenprobe.TokenValidity, map[string][]tokenprobe.CapabilityResult) {
		gotSecrets, gotVars, gotCC = secrets, vars, cc
		for _, r := range reqs {
			gotReqs = append(gotReqs, r.Name)
		}
		// Built as locals, not inline in the return: gofmt 1.25 and 1.27 indent a
		// multi-value return of composite literals differently.
		validity := map[string]tokenprobe.TokenValidity{
			"LINODE_API_TOKEN":   {Name: "LINODE_API_TOKEN", Status: tokenprobe.VInvalid, Detail: "401"},
			"E2E_DISPATCH_TOKEN": {Name: "E2E_DISPATCH_TOKEN", Status: tokenprobe.VWarn, Detail: "expires in 3d"},
		}
		caps := map[string][]tokenprobe.CapabilityResult{
			"OPENBAO_SECRETS_WRITE_TOKEN": {
				{Name: "OPENBAO_SECRETS_WRITE_TOKEN", Op: "write infra-<region> environment secrets", Status: tokenprobe.CapDenied, Detail: "403"},
				{Name: "OPENBAO_SECRETS_WRITE_TOKEN", Op: "read/write REPO-level Actions secrets", Status: tokenprobe.CapOK},
			},
			"GHCR_READ_TOKEN": {{Name: "GHCR_READ_TOKEN", Op: "pull", Status: tokenprobe.CapDenied, Detail: "403"}},
		}
		return validity, caps
	}
	res := Preflight(context.Background(), Config{Lane: LanePlatform, SHA: testSHA, InstanceRepo: "o/r"}, get, "main", false, d)

	if gotSecrets["LINODE_API_TOKEN"] != "lin" || gotVars["TF_STATE_BUCKET"] != "b" || gotSecrets["TF_STATE_BUCKET"] != "" {
		t.Errorf("values not split as envreq splits them: secrets=%v vars=%v", gotSecrets, gotVars)
	}
	if gotCC.Repo != "o/r" || gotCC.Region != defaultEnv {
		t.Errorf("scope context = %+v", gotCC)
	}
	if len(gotReqs) != len(Requirements(LanePlatform)) {
		t.Errorf("probed %v", gotReqs)
	}
	if len(res.Problems) != 2 {
		t.Fatalf("want the dead token and the denied grant, got %+v", res.Problems)
	}
	if !strings.Contains(res.Problems[0].What, "LINODE_API_TOKEN is set but does not work: 401") ||
		!strings.Contains(strings.Join(res.Problems[0].Fix, " "), "cloud.linode.com/profile/tokens") {
		t.Errorf("dead token: %+v", res.Problems[0])
	}
	op := "write infra-<region> environment secrets"
	if !strings.Contains(res.Problems[1].What, "OPENBAO_SECRETS_WRITE_TOKEN cannot "+op) ||
		res.Problems[1].Fix[0] != tokenprobe.CapabilityHint("OPENBAO_SECRETS_WRITE_TOKEN", op) || res.Problems[1].Fix[0] == "" {
		t.Errorf("denied grant must carry its own hint: %+v", res.Problems[1])
	}
	w := strings.Join(res.Warnings, "\n")
	if !strings.Contains(w, "E2E_DISPATCH_TOKEN: expires in 3d") || !strings.Contains(w, "GHCR_READ_TOKEN cannot pull") {
		t.Errorf("warnings = %v", res.Warnings)
	}
}

// The infra lane has no repo to scope GitHub grants to, and never asks about
// the platform's tokens.
func TestInfraProbeHasNoRepoAndNoGitHubTokens(t *testing.T) {
	var cc tokenprobe.CapContext
	var names []string
	d := deps(allTools, fakeHTTP(200, 200))
	d.Probe = func(reqs []envreq.Requirement, _, _ map[string]string, c tokenprobe.CapContext) (map[string]tokenprobe.TokenValidity, map[string][]tokenprobe.CapabilityResult) {
		cc = c
		for _, r := range reqs {
			names = append(names, r.Name)
		}
		return nil, nil
	}
	Preflight(context.Background(), Config{Lane: LaneInfra, SHA: testSHA, InstanceRepo: "o/r"}, func(k string) string { return fullCreds[k] }, "main", false, d)
	if cc.Repo != "" || len(names) != 6 || strings.Contains(strings.Join(names, " "), "OPENBAO") {
		t.Errorf("infra probe: repo=%q names=%v", cc.Repo, names)
	}
}

// Credentials come from the template checkout's .llz/secrets.env and vars.env —
// the files `llz tokens` writes — and the environment overrides them.
func TestRunReadsTheLLZFilesAndTheEnvironmentWins(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".llz"), 0o700); err != nil {
		t.Fatal(err)
	}
	secret := map[string]bool{}
	for _, c := range Creds() {
		secret[c.Name] = c.Secret
	}
	var sec, vars strings.Builder
	for k, v := range fullCreds {
		if secret[k] {
			fmt.Fprintf(&sec, "%s=%s\n", k, v)
		} else {
			fmt.Fprintf(&vars, "%s=%s\n", k, v)
		}
	}
	for name, body := range map[string]string{"secrets.env": sec.String(), "vars.env": vars.String()} {
		if err := os.WriteFile(filepath.Join(root, ".llz", name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ex := &fakeExec{}
	e, out := driverEnv(t, ex, map[string]string{"LINODE_API_TOKEN": "from-env"})
	var probed string
	e.Preflight.Probe = func(_ []envreq.Requirement, secrets, _ map[string]string, _ tokenprobe.CapContext) (map[string]tokenprobe.TokenValidity, map[string][]tokenprobe.CapabilityResult) {
		probed = secrets["LINODE_API_TOKEN"]
		return nil, nil
	}
	o := Options{Config: Config{Lane: LanePlatform, SHA: testSHA, TemplateRoot: root}, CheckOnly: true}
	if err := Run(context.Background(), o, e); err != nil {
		t.Fatalf("all credentials in .llz, yet: %v\n%s", err, out.String())
	}
	if probed != "from-env" {
		t.Errorf("the environment must override .llz/secrets.env; probe saw %q", probed)
	}
}

func TestParseLane(t *testing.T) {
	if _, err := ParseLane("bogus"); err == nil {
		t.Fatal("accepted a bogus lane")
	}
	if l, err := ParseLane("platform"); err != nil || l != LanePlatform {
		t.Fatal(l, err)
	}
}
