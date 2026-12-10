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
// NAMES MATCH THE GITHUB PIPELINE. Each credential is called what the instance's
// infra-<env> environment calls it (envreq.E2ERequirements is the source of
// truth there; a test pins that every name used here that envreq also knows is
// required by it, so the two cannot silently diverge). An operator who already
// has these values from the GitHub setup copies them across unchanged.

import (
	"fmt"
	"io"
	"sort"
	"strings"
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

// Cred is one credential or setting the run reads.
type Cred struct {
	Name string
	// Lanes that need it. A platform run needs everything an infra run does.
	Lanes []Lane
	// Optional credentials are reported when absent but do not block the run.
	Optional bool
	// Secret values are never echoed.
	Secret bool
	// What it is, in a few words.
	What string
	// Fix is the next step(s), in order. Concrete: a URL, a command, the scopes.
	Fix []string
}

func (c Cred) neededBy(l Lane) bool {
	for _, x := range c.Lanes {
		if x == l || (l == LanePlatform && x == LaneInfra) {
			return true
		}
	}
	return false
}

// both is the lane set for a credential every run needs.
var both = []Lane{LaneInfra}

// platformOnly is the lane set for a credential only the platform lane needs.
var platformOnly = []Lane{LanePlatform}

// Creds is the full table, in the order the report prints it.
func Creds() []Cred {
	return []Cred{
		{
			Name: "LINODE_API_TOKEN", Lanes: both, Secret: true,
			What: "Linode personal access token that creates and destroys the e2e resources",
			Fix: []string{
				"Create one at https://cloud.linode.com/profile/tokens with Read/Write on: Kubernetes, Linodes, VPCs, Firewalls, NodeBalancers, Volumes, Object Storage (add Databases and Domains if you use them).",
				"Give it any label EXCEPT llz-<env>-broad-pat (llz-e2e-broad-pat by default): the in-cluster rotator revokes older tokens with that label, which would kill your run's own credential mid-teardown.",
			},
		},
		{
			Name: "TF_STATE_BUCKET", Lanes: both,
			What: "Object Storage bucket that holds the OpenTofu state",
			Fix: []string{
				"Reuse the e2e instance's bucket name (repo variable TF_STATE_BUCKET on the instance repo), or create one: Cloud Manager -> Object Storage -> Create Bucket.",
				"Keys are cluster/<env>/, object-storage/<env>/ and databases/<env>/terraform.tfstate. Use a different --env from any GitHub-run e2e sharing this bucket, or the two will overwrite each other's state.",
			},
		},
		{
			Name: "TF_STATE_ENDPOINT", Lanes: both,
			What: "S3 endpoint of the bucket's Object Storage cluster",
			Fix:  []string{"https://<obj-cluster>.linodeobjects.com, e.g. https://us-ord-1.linodeobjects.com (the cluster the bucket lives in)."},
		},
		{
			Name: "TF_STATE_ACCESS_KEY", Lanes: both, Secret: true,
			What: "Object Storage access key with read/write on the state bucket",
			Fix:  []string{"Cloud Manager -> Object Storage -> Access Keys -> Create Access Key, Limited Access, Read/Write on the state bucket only. Paste the access key here."},
		},
		{
			Name: "TF_STATE_SECRET_KEY", Lanes: both, Secret: true,
			What: "secret half of TF_STATE_ACCESS_KEY",
			Fix:  []string{"Shown once when the access key is created; create a new key if it was not saved."},
		},
		{
			Name: "TF_STATE_ENCRYPTION_PASSPHRASE", Lanes: both, Secret: true,
			What: "OpenTofu state-encryption passphrase (ADR 0007)",
			Fix: []string{
				"For a fresh state prefix, generate one: openssl rand -base64 32",
				"For state that already exists under this bucket and --env, it MUST be the passphrase that state was written with, or init fails to decrypt it.",
			},
		},
		{
			Name: "E2E_INSTANCE_REPO", Lanes: platformOnly,
			What: "GitHub repo (<owner>/<name>) the instantiated e2e instance is force-pushed to; the cluster's Argo CD pulls from it",
			Fix: []string{
				"Use the existing e2e repo (template repo variable E2E_INSTANCE_REPO), or create an empty repo you can force-push to.",
				"It needs an Environment named infra-<env> (Settings -> Environments) — OpenBao's seal key and recovery keys are written there.",
				"Everything in it is overwritten on every run.",
			},
		},
		{
			Name: "E2E_DISPATCH_TOKEN", Lanes: platformOnly, Secret: true,
			What: "GitHub token that force-pushes the instance to E2E_INSTANCE_REPO",
			Fix:  []string{"Fine-grained PAT at https://github.com/settings/personal-access-tokens/new scoped to E2E_INSTANCE_REPO with Contents: Read and write, and Workflows: Read and write (the instance carries .github/workflows)."},
		},
		{
			Name: "APL_VALUES_REPO_TOKEN", Lanes: platformOnly, Secret: true,
			What: "GitHub token the cluster's Argo CD and apl-operator use to read and write the instance repo",
			Fix:  []string{"Fine-grained PAT at https://github.com/settings/personal-access-tokens/new scoped to E2E_INSTANCE_REPO with Contents: Read and write. Authorize it for SSO if the org enforces SSO."},
		},
		{
			Name: "OPENBAO_SECRETS_WRITE_TOKEN", Lanes: platformOnly, Secret: true,
			What: "GitHub token that stores OpenBao's seal and recovery keys in the instance repo's infra-<env> environment",
			Fix: []string{
				"Fine-grained PAT scoped to E2E_INSTANCE_REPO with Actions, Environments and Secrets: Read and write.",
				"Its owner must be an admin of the infra-<env> environment.",
			},
		},
		{
			Name: "LINODE_DNS_TOKEN", Lanes: platformOnly, Optional: true, Secret: true,
			What: "Linode token with Domains read/write, for cert-manager DNS-01",
			Fix:  []string{"Only needed if the e2e env uses DNS-01 certificates; without it a placeholder is used and DNS-backed certs do not issue."},
		},
		{
			Name: "GHCR_READ_TOKEN", Lanes: platformOnly, Optional: true, Secret: true,
			What: "read:packages token for GHCR",
			Fix:  []string{"Leave unset: the first-party charts and images are public. Needed only for a private fork's packages."},
		},
	}
}

// Gap is one unmet requirement found by Check.
type Gap struct {
	Cred Cred
}

// Check returns the missing required credentials and the missing optional ones,
// for lane, reading through get (environment first, then the credential file —
// the caller composes that).
func Check(l Lane, get func(string) string) (missing, optional []Gap) {
	for _, c := range Creds() {
		if !c.neededBy(l) || strings.TrimSpace(get(c.Name)) != "" {
			continue
		}
		if c.Optional {
			optional = append(optional, Gap{c})
		} else {
			missing = append(missing, Gap{c})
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
// problem, each with its next step, then a paste-ready block for the credential
// file. It writes nothing when there is nothing to say.
func Report(w io.Writer, l Lane, credFile string, tools []Tool, missing, optional []Gap, problems []Problem) {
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
		step(fmt.Sprintf("Set %s — %s", g.Cred.Name, g.Cred.What), g.Cred.Fix)
	}
	if len(missing) > 0 {
		names := make([]string, 0, len(missing))
		for _, g := range missing {
			names = append(names, g.Cred.Name)
		}
		sort.Strings(names)
		fmt.Fprintf(w, "\nPut the values in %s (gitignored — .llz/ is in .gitignore), or export them:\n\n", credFile)
		for _, name := range names {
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
