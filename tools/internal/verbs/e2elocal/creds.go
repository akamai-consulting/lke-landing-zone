package e2elocal

// creds.go — what a local e2e needs before it may touch anything, and what to do
// about each thing that is missing.
//
// THE CONTRACT: `llz ci e2e-local` checks EVERYTHING here first and, if anything
// required is absent, prints every gap with its next step and exits non-zero
// BEFORE any cloud or GitHub call. A run that dies forty minutes in, with a
// cluster up, because a token was never set is the failure this file prevents —
// and that run would also leave the operator to tear down by hand.
//
// It reports ALL gaps at once, not the first. Fixing one, re-running, and finding
// the next is the loop it exists to break.
//
// THE LIST IS envreq's. Which credentials exist, which are secret and which are
// required come from envreq.E2ERequirements — the table `llz doctor` and `llz
// tokens` read — so a credential added to the GitHub setup cannot be missed
// here. This file adds only what a laptop run alone knows: the lane, and how to
// get each one. The values come from the same .llz/secrets.env and
// .llz/vars.env `llz tokens` writes, so nothing is copied into a second file.

import (
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/akamai-consulting/lke-landing-zone/tools/internal/shared/envreq"
)

// Lane is how much of the e2e to run.
type Lane string

const (
	// LaneInfra provisions the substrate — VPC, LKE-E cluster, object storage,
	// databases — proves a re-plan is a no-op, and destroys it. It needs Linode
	// and the state bucket, and no GitHub write access.
	LaneInfra Lane = "infra"
	// LanePlatform is LaneInfra plus the OpenBao/APL bootstrap, converge and the
	// assert suite. The cluster's Argo CD pulls from a real GitHub repo, so this
	// lane needs one and the tokens to push to it.
	LanePlatform Lane = "platform"
)

// ParseLane accepts the --lane flag value.
func ParseLane(s string) (Lane, error) {
	switch Lane(s) {
	case LaneInfra, LanePlatform:
		return Lane(s), nil
	}
	return "", fmt.Errorf("--lane must be %q or %q, got %q", LaneInfra, LanePlatform, s)
}

// Cred is one credential or setting the run reads: envreq's requirement (name,
// secrecy, required-ness — the GitHub setup's source of truth), plus what only a
// laptop run knows: which lane needs it and how to get it.
type Cred struct {
	envreq.Requirement
	Lane Lane
	// Fix is the next step(s), in order. Concrete: a URL, a command, the scopes.
	Fix []string
}

func (c Cred) neededBy(l Lane) bool { return c.Lane == LaneInfra || c.Lane == l }

// laneOf places every envreq requirement a local run reads. Together with
// notLocal it must cover envreq.E2ERequirements(true) exactly — a test fails on
// a name in neither, so a requirement added to the GitHub setup forces a
// decision here instead of being silently unchecked.
var laneOf = map[string]Lane{
	"LINODE_API_TOKEN":               LaneInfra,
	"TF_STATE_BUCKET":                LaneInfra,
	"TF_STATE_ENDPOINT":              LaneInfra,
	"TF_STATE_ACCESS_KEY":            LaneInfra,
	"TF_STATE_SECRET_KEY":            LaneInfra,
	"TF_STATE_ENCRYPTION_PASSPHRASE": LaneInfra,
	// The platform lane's Argo CD pulls from a real GitHub repo, so it needs
	// one and the tokens to push to it; the infra lane needs neither.
	"E2E_INSTANCE_REPO":           LanePlatform,
	"E2E_DISPATCH_TOKEN":          LanePlatform,
	"APL_VALUES_REPO_TOKEN":       LanePlatform,
	"OPENBAO_SECRETS_WRITE_TOKEN": LanePlatform,
	"LINODE_DNS_TOKEN":            LanePlatform,
	"GHCR_READ_TOKEN":             LanePlatform,
	"GHCR_USERNAME":               LanePlatform,
}

// notLocal is every envreq requirement a laptop run does not read, and why.
var notLocal = map[string]string{
	"TF_IMAGE":          "the CI container image; a local run uses the tools on PATH",
	"KUBE_IMAGE":        "the CI container image; a local run uses the tools on PATH",
	"E2E_LINODE_REGION": "--region",
	"E2E_OBJ_CLUSTER":   "--obj-cluster",
	"HARBOR_URL":        "resolved during the run by `llz ci resolve-harbor-url`",
}

// fixes is how to get each credential, for a laptop run. Required ones must
// have an entry (a test pins it): a gap reported with no next step is the
// fix-one-rerun-find-the-next loop this file exists to break.
var fixes = map[string][]string{
	"LINODE_API_TOKEN": {
		"Create one at https://cloud.linode.com/profile/tokens with Read/Write on: Kubernetes, Linodes, VPCs, Firewalls, NodeBalancers, Volumes, Object Storage (add Databases and Domains if you use them).",
		"Give it any label EXCEPT llz-<env>-broad-pat: the in-cluster rotator revokes older tokens with that label, which would kill your run's own credential mid-teardown.",
	},
	"TF_STATE_BUCKET": {
		"Reuse the e2e instance's bucket name (repo variable TF_STATE_BUCKET on the instance repo), or create one: Cloud Manager -> Object Storage -> Create Bucket.",
		"Keys are cluster/<env>/, object-storage/<env>/ and databases/<env>/terraform.tfstate. The default --env is e2e-local so a run cannot share state with the GitHub e2e's; keep it different from any env a GitHub run uses in this bucket.",
	},
	"TF_STATE_ENDPOINT": {"https://<obj-cluster>.linodeobjects.com, e.g. https://us-ord-1.linodeobjects.com (the cluster the bucket lives in)."},
	"TF_STATE_ACCESS_KEY": {
		"Cloud Manager -> Object Storage -> Access Keys -> Create Access Key, Limited Access, Read/Write on the state bucket only. Paste the access key here.",
	},
	"TF_STATE_SECRET_KEY": {"Shown once when the access key is created; create a new key if it was not saved."},
	"TF_STATE_ENCRYPTION_PASSPHRASE": {
		"For a fresh state prefix, generate one: openssl rand -base64 32",
		"For state that already exists under this bucket and --env, it MUST be the passphrase that state was written with, or init fails to decrypt it.",
	},
	"E2E_INSTANCE_REPO": {
		"Use the existing e2e repo (template repo variable E2E_INSTANCE_REPO), or create an empty repo you can force-push to.",
		"It needs an Environment named infra-<env> (Settings -> Environments) — OpenBao's seal key and recovery keys are written there.",
		"Everything in it is overwritten on every run.",
	},
	"E2E_DISPATCH_TOKEN": {
		"The GitHub e2e's token (classic, repo + workflow) works as is. A local run only force-pushes, so a fine-grained PAT at https://github.com/settings/personal-access-tokens/new scoped to E2E_INSTANCE_REPO with Contents and Workflows: Read and write is enough (the instance carries .github/workflows).",
	},
	"APL_VALUES_REPO_TOKEN": {
		"Fine-grained PAT at https://github.com/settings/personal-access-tokens/new scoped to E2E_INSTANCE_REPO with Contents: Read and write. Authorize it for SSO if the org enforces SSO.",
	},
	"OPENBAO_SECRETS_WRITE_TOKEN": {
		"Fine-grained PAT scoped to E2E_INSTANCE_REPO with Actions, Environments and Secrets: Read and write.",
		"Its owner must be an admin of the infra-<env> environment.",
	},
	"LINODE_DNS_TOKEN": {"Only needed if the e2e env uses DNS-01 certificates; without it a placeholder is used and DNS-backed certs do not issue."},
	"GHCR_READ_TOKEN":  {"Leave unset: the first-party charts and images are public. Needed only for a private fork's packages."},
	"GHCR_USERNAME":    {"Owner of GHCR_READ_TOKEN; only with it."},
}

// Creds is every credential a local run reads, infra lane first, each in
// envreq's order.
func Creds() []Cred {
	var infra, platform []Cred
	for _, r := range envreq.E2ERequirements(true) {
		l, ok := laneOf[r.Name]
		if !ok {
			continue
		}
		c := Cred{Requirement: r, Lane: l, Fix: fixes[r.Name]}
		if l == LaneInfra {
			infra = append(infra, c)
		} else {
			platform = append(platform, c)
		}
	}
	return append(infra, platform...)
}

// Requirements is the envreq view of what lane reads, for the token probes.
func Requirements(l Lane) []envreq.Requirement {
	var out []envreq.Requirement
	for _, c := range Creds() {
		if c.neededBy(l) {
			out = append(out, c.Requirement)
		}
	}
	return out
}

// Gap is one unmet requirement found by Check.
type Gap struct {
	Cred Cred
}

// Check returns the missing required credentials and the missing optional ones,
// for lane, reading through get (environment first, then .llz/secrets.env and
// .llz/vars.env — the caller composes that).
func Check(l Lane, get func(string) string) (missing, optional []Gap) {
	for _, c := range Creds() {
		if !c.neededBy(l) || strings.TrimSpace(get(c.Name)) != "" {
			continue
		}
		if c.Required {
			missing = append(missing, Gap{c})
		} else {
			optional = append(optional, Gap{c})
		}
	}
	return missing, optional
}

// Tool is one binary the run shells out to.
type Tool struct {
	Name    string
	Lanes   []Lane
	Install string
}

// Tools is every binary the steps call, besides llz itself.
func Tools() []Tool {
	both, platformOnly := []Lane{LaneInfra}, []Lane{LanePlatform}
	return []Tool{
		{"git", both, "https://git-scm.com/downloads (or: xcode-select --install)"},
		{"copier", both, "pipx install copier"},
		{"tofu", both, "brew install opentofu  (https://opentofu.org/docs/intro/install/)"},
		{"kubectl", both, "brew install kubectl  (CI pins 1.34.10)"},
		{"gh", platformOnly, "brew install gh  (used to write OpenBao's keys to the infra-<env> environment)"},
	}
}

// MissingTools returns the tools lane needs that look cannot find.
func MissingTools(l Lane, look func(string) (string, error)) []Tool {
	var out []Tool
	for _, t := range Tools() {
		need := false
		for _, x := range t.Lanes {
			if x == l || (l == LanePlatform && x == LaneInfra) {
				need = true
			}
		}
		if !need {
			continue
		}
		if _, err := look(t.Name); err != nil {
			out = append(out, t)
		}
	}
	return out
}

// Problem is a precondition that is neither a credential nor a tool — a commit
// not pushed, an image not built — with its own next step.
type Problem struct {
	What string
	Fix  []string
}

// Report writes the full preflight verdict: every missing tool, credential and
// problem, each with its next step, then paste-ready blocks for llzDir's
// secrets.env and vars.env. It writes nothing when there is nothing to say.
func Report(w io.Writer, l Lane, llzDir string, tools []Tool, missing, optional []Gap, problems []Problem) {
	if len(tools) == 0 && len(missing) == 0 && len(problems) == 0 && len(optional) == 0 {
		return
	}
	blocking := len(tools) + len(missing) + len(problems)
	if blocking > 0 {
		fmt.Fprintf(w, "e2e-local (%s lane) cannot start: %d thing(s) to fix first. Nothing has been created.\n", l, blocking)
	}
	n := 0
	step := func(title string, fixes []string) {
		n++
		fmt.Fprintf(w, "\n%d. %s\n", n, title)
		for _, f := range fixes {
			fmt.Fprintf(w, "   -> %s\n", f)
		}
	}
	for _, t := range tools {
		step(fmt.Sprintf("Install %s (not on PATH)", t.Name), []string{t.Install})
	}
	for _, p := range problems {
		step(p.What, p.Fix)
	}
	for _, g := range missing {
		step(fmt.Sprintf("Set %s — %s", g.Cred.Name, g.Cred.How), g.Cred.Fix)
	}
	var secrets, vars []string
	for _, g := range missing {
		if g.Cred.Secret {
			secrets = append(secrets, g.Cred.Name)
		} else {
			vars = append(vars, g.Cred.Name)
		}
	}
	if len(missing) > 0 {
		fmt.Fprintf(w, "\nPut the values in %s (the files `llz tokens` writes; .llz/ is gitignored), or export them:\n", llzDir)
	}
	for _, block := range []struct {
		file  string
		names []string
	}{{"secrets.env", secrets}, {"vars.env", vars}} {
		if len(block.names) == 0 {
			continue
		}
		sort.Strings(block.names)
		fmt.Fprintf(w, "\n  # %s\n", block.file)
		for _, name := range block.names {
			fmt.Fprintf(w, "  %s=\n", name)
		}
	}
	if len(optional) > 0 {
		fmt.Fprintf(w, "\nOptional, not set (the run proceeds without them):\n")
		for _, g := range optional {
			fmt.Fprintf(w, "  - %s: %s\n", g.Cred.Name, strings.Join(g.Cred.Fix, " "))
		}
	}
	if blocking > 0 {
		fmt.Fprintf(w, "\nThen re-run: make ci-local-e2e LANE=%s\n", l)
	}
}
