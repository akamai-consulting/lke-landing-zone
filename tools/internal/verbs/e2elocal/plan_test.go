package e2elocal

import (
	"regexp"
	"strings"
	"testing"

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

// Every name this table shares with envreq — the GitHub setup's source of truth —
// must agree on secrecy, so an operator copying values across is not told one is
// public when the pipeline treats it as secret.
func TestCredsAgreeWithEnvreq(t *testing.T) {
	gh := map[string]envreq.Requirement{}
	for _, r := range envreq.E2ERequirements(true) {
		gh[r.Name] = r
	}
	shared := 0
	for _, c := range Creds() {
		r, ok := gh[c.Name]
		if !ok {
			continue
		}
		shared++
		if r.Secret != c.Secret {
			t.Errorf("%s: secret=%v here, %v in envreq", c.Name, c.Secret, r.Secret)
		}
		if r.Required && c.Optional {
			t.Errorf("%s: envreq requires it, this table calls it optional", c.Name)
		}
	}
	if shared < 10 {
		t.Fatalf("only %d names shared with envreq — the tables have drifted apart", shared)
	}
}
