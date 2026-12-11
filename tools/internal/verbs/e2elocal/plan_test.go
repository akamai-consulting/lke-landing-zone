package e2elocal

import (
	"regexp"
	"strings"
	"testing"

	"github.com/akamai-consulting/lke-landing-zone/tools/internal/shared/credguide"
	"github.com/akamai-consulting/lke-landing-zone/tools/internal/shared/envreq"
)

const testSHA = "0123456789abcdef0123456789abcdef01234567"

func plans() map[string][]Step {
	return map[string][]Step{
		"infra":    Plan(Config{Lane: LaneInfra, SHA: testSHA, TemplateRoot: "/t"}),
		"platform": Plan(Config{Lane: LanePlatform, SHA: testSHA, TemplateRoot: "/t", InstanceRepo: "o/r", DestroyData: true}),
	}
}

func TestPlanPhasesAreInOrderAndTeardownIsLastAndAlways(t *testing.T) {
	order := map[Phase]int{PhaseInstantiate: 0, PhaseProvision: 1, PhaseBootstrap: 2, PhaseReplan: 3, PhaseTeardown: 4}
	for lane, steps := range plans() {
		last := -1
		for _, st := range steps {
			o, ok := order[st.Phase]
			if !ok {
				t.Fatalf("%s: step %q has no phase", lane, st.Name)
			}
			if o < last {
				t.Errorf("%s: step %q (%s) is out of phase order", lane, st.Name, st.Phase)
			}
			last = o
			if st.Phase == PhaseTeardown && !st.Always {
				t.Errorf("%s: teardown step %q must be Always", lane, st.Name)
			}
			if st.Src == "" {
				t.Errorf("%s: step %q does not say which workflow step it replays", lane, st.Name)
			}
			if st.Func == nil && len(st.Argv) == 0 {
				t.Errorf("%s: step %q has nothing to run", lane, st.Name)
			}
		}
	}
}

// The infra lane must not push anything or need GitHub write tokens.
func TestInfraLaneNeverPushesOrBootstraps(t *testing.T) {
	for _, st := range plans()["infra"] {
		j := strings.Join(st.Argv, " ")
		if st.Phase == PhaseBootstrap || strings.Contains(j, "git push") || strings.Contains(j, "clear-cluster-secrets") {
			t.Errorf("infra lane includes %q", st.Name)
		}
	}
}

// Secrets travel in the environment, never in argv, which is printed.
func TestNoSecretInAnyArgv(t *testing.T) {
	secret := map[string]bool{}
	for _, c := range Creds() {
		if c.Secret {
			secret[c.Name] = true
		}
	}
	secret["E2E_DISPATCH_TOKEN_BASIC"] = true
	ref := regexp.MustCompile(`\$\{([A-Z0-9_]+)\}`)
	for lane, steps := range plans() {
		for _, st := range steps {
			for _, a := range append(append([]string{}, st.Argv...), st.PipeTo...) {
				for _, m := range ref.FindAllStringSubmatch(a, -1) {
					if secret[m[1]] {
						t.Errorf("%s: step %q puts secret %s on its command line", lane, st.Name, m[1])
					}
				}
			}
		}
	}
}

// The ordering constraints the workflows state in comments.
func TestPlanOrderingConstraints(t *testing.T) {
	steps := plans()["platform"]
	idx := func(name string) int {
		for i, st := range steps {
			if st.Name == name {
				return i
			}
		}
		t.Fatalf("no step %q", name)
		return -1
	}
	before := func(a, b string) {
		if idx(a) > idx(b) {
			t.Errorf("%q must run before %q", a, b)
		}
	}
	// llz-bootstrap-openbao.yml:805-811: the suite's broad-pat lane rotates the PAT.
	before("volume encryption", "assert suite")
	before("tofu apply (cluster)", "install apl-core + Argo CD bootstrap")
	before("tofu destroy (cluster)", "delete the VPC")
	before("delete the VPC", "nothing leaked")
	before("tofu destroy (databases)", "nothing leaked")
}

func TestDestroyDataIsOptIn(t *testing.T) {
	for _, st := range Plan(Config{Lane: LaneInfra, SHA: testSHA}) {
		if strings.Contains(st.Name, "tofu destroy (databases)") || strings.Contains(st.Name, "tofu destroy (object-storage)") {
			t.Fatalf("data roots destroyed without --destroy-data: %q", st.Name)
		}
	}
}

// Every envreq requirement is either read by a local run (laneOf) or named as
// not read, with a reason (notLocal) — never neither, never both — and nothing
// here names a requirement envreq does not have. A credential added to the
// GitHub setup therefore fails this test until someone decides what a laptop
// run does with it, instead of going unchecked by the preflight.
func TestEveryEnvreqRequirementIsPlacedLocally(t *testing.T) {
	reqs := envreq.E2ERequirements(true)
	if len(reqs) < 10 {
		t.Fatalf("envreq lists %d requirements — this test would be vacuous", len(reqs))
	}
	known := map[string]bool{}
	for _, r := range reqs {
		known[r.Name] = true
		_, in := laneOf[r.Name]
		_, out := notLocal[r.Name]
		if in == out {
			t.Errorf("%s: must be in exactly one of laneOf and notLocal (in=%v, out=%v)", r.Name, in, out)
		}
		if in && r.Required && len(fixFor(r.Name)) == 0 {
			t.Errorf("%s: required, but the preflight has no next step to print for it", r.Name)
		}
	}
	for _, m := range []map[string]bool{keys(laneOf), keys(notLocal), keys(localFix)} {
		for name := range m {
			if !known[name] {
				t.Errorf("%s: not an envreq requirement (renamed or removed?)", name)
			}
		}
	}
}

// The token advice is credguide's, word for word — the same text `llz tokens`
// prints — not a local restatement of it. OPENBAO_SECRETS_WRITE_TOKEN is the
// credential whose advice has drifted three times; it is the one checked.
func TestTokenAdviceIsCredguides(t *testing.T) {
	for _, name := range []string{"OPENBAO_SECRETS_WRITE_TOKEN", "E2E_DISPATCH_TOKEN", "LINODE_API_TOKEN"} {
		g, ok := credguide.For(name)
		if !ok || g.Note == "" {
			t.Fatalf("%s: credguide has no note — nothing to compare", name)
		}
		fix := strings.Join(fixFor(name), "\n")
		if !strings.Contains(fix, g.URL) || !strings.Contains(fix, g.Note) {
			t.Errorf("%s: fix does not carry credguide's link and note:\n%s", name, fix)
		}
	}
}

func keys[V any](m map[string]V) map[string]bool {
	out := map[string]bool{}
	for k := range m {
		out[k] = true
	}
	return out
}
