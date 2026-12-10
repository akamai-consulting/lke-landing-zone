package e2elocal

// env.go — the environment every step starts from.
//
// On a runner this is assembled from three places at once: the workflow's
// `env:` blocks, the infra-<env> Environment's secrets, and what composite
// actions append to GITHUB_ENV (TF_ENCRYPTION above all). Here it is assembled
// once, from the operator's credentials, under the SAME names, so each llz verb
// finds what it reads in CI.
//
// HOME IS THE RUN'S, NOT THE OPERATOR'S. The bootstrap verbs write the
// cluster-admin kubeconfig to $HOME/.kube/config (llz-bootstrap-openbao.yml
// relies on that default), the module fetch needs a git URL rewrite, and the
// instance commit needs an identity. All three would otherwise land in the
// operator's real ~/.kube/config and ~/.gitconfig. Pointing HOME into the run
// directory keeps every one of them there.

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/akamai-consulting/lke-landing-zone/tools/internal/shared/tfenc"
)

// dnsPlaceholder is what bootstrap-cluster receives when LINODE_DNS_TOKEN is
// unset — the same literal llz-bootstrap-openbao.yml:307-330 substitutes.
const dnsPlaceholder = "placeholder-set-LINODE_DNS_TOKEN-to-enable-dns"

// Layout is where a run keeps its files.
type Layout struct {
	// RunDir is the run's root; everything below is inside it.
	RunDir string
}

// InstanceDir is the instantiated instance.
func (l Layout) InstanceDir() string { return filepath.Join(l.RunDir, "instance") }

// Home is the HOME every step runs with.
func (l Layout) Home() string { return filepath.Join(l.RunDir, "home") }

// Temp is RUNNER_TEMP.
func (l Layout) Temp() string { return filepath.Join(l.RunDir, "tmp") }

// gitconfig is written to the run's HOME.
//
// The rewrite is the composite actions' git-auth.sh, minus the token: the
// rendered module sources are git::ssh://git@github.com/<org>/lke-landing-zone,
// the template repo is public, and a laptop may have no SSH key for GitHub —
// so fetch them anonymously over HTTPS instead.
const gitconfig = `[user]
	name = llz e2e-local
	email = e2e-local@users.noreply.github.com
[url "https://github.com/"]
	insteadOf = ssh://git@github.com/
	insteadOf = git@github.com:
[init]
	defaultBranch = main
`

// Prepare creates the run's directories and its HOME's gitconfig.
func (l Layout) Prepare() error {
	for _, d := range []string{l.Home(), filepath.Join(l.Home(), ".kube"), l.Temp()} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	return os.WriteFile(filepath.Join(l.Home(), ".gitconfig"), []byte(gitconfig), 0o600)
}

// BaseEnv builds the step environment. ambient is the process environment;
// get reads a credential (environment first, then the credential file). llz
// is this binary, whose directory goes first on PATH so a verb that shells
// out to `llz` runs this build too.
func BaseEnv(c Config, l Layout, ambient []string, get func(string) string, llz string) (map[string]string, error) {
	c = c.withDefaults()
	env := map[string]string{}
	for _, kv := range ambient {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	// Every credential under its pipeline name, whether it came from the
	// environment or the file.
	for _, cr := range Creds() {
		if v := get(cr.Name); v != "" {
			env[cr.Name] = v
		}
	}
	for _, k := range []string{"TF_STATE_ENCRYPTION_KEY_NAME", "GHCR_USERNAME", "ORPHAN_THRESHOLD"} {
		if v := get(k); v != "" {
			env[k] = v
		}
	}
	tfEnc, err := tfenc.Build(tfenc.Config{Passphrase: get("TF_STATE_ENCRYPTION_PASSPHRASE"), KeyName: get("TF_STATE_ENCRYPTION_KEY_NAME")})
	if err != nil {
		return nil, err
	}
	set := map[string]string{
		// The names each consumer reads (tfenc.derived documents the mapping).
		"LINODE_TOKEN":          get("LINODE_API_TOKEN"),
		"AWS_ACCESS_KEY_ID":     get("TF_STATE_ACCESS_KEY"),
		"AWS_SECRET_ACCESS_KEY": get("TF_STATE_SECRET_KEY"),
		"AWS_ENDPOINT_URL_S3":   get("TF_STATE_ENDPOINT"),
		"TF_ENCRYPTION":         tfEnc,
		"TF_IN_AUTOMATION":      "true",
		"REGION":                c.Env,
		"HOME":                  l.Home(),
		"KUBECONFIG":            filepath.Join(l.Home(), ".kube", "config"),
		"RUNNER_TEMP":           l.Temp(),
		"LLZ_PHASE_LOG":         filepath.Join(l.Temp(), "llz-phases.jsonl"),
		"E2E_INSTANCE_DIR":      l.InstanceDir(),
		"PATH":                  filepath.Dir(llz) + string(os.PathListSeparator) + env["PATH"],
		"GITHUB_SERVER_URL":     "https://github.com",
	}
	if env["ORPHAN_THRESHOLD"] == "" {
		set["ORPHAN_THRESHOLD"] = "5"
	}
	// The operator's own gh login lives under their real HOME, which steps do
	// not see; nothing here may silently fall back to it.
	delete(env, "GH_TOKEN")
	delete(env, "GITHUB_TOKEN")
	if c.Lane == LanePlatform {
		set["GH_REPO"] = c.InstanceRepo
		set["GH_HOST"] = "github.com"
		set["INSTANCE_REPO"] = c.InstanceRepo
		// llz-bootstrap-openbao.yml's job env: every `gh secret set` the
		// bootstrap does (seal key, recovery keys, root token) uses this.
		set["GH_TOKEN"] = get("OPENBAO_SECRETS_WRITE_TOKEN")
		set["E2E_DISPATCH_TOKEN_BASIC"] = base64.StdEncoding.EncodeToString([]byte("x-access-token:" + get("E2E_DISPATCH_TOKEN")))
		// Only bootstrap-cluster gets the placeholder (as in CI): validate-tokens
		// must see an unset token as unset, not probe a fake one.
		set["LINODE_DNS_TOKEN_FOR_BOOTSTRAP"] = get("LINODE_DNS_TOKEN")
		if set["LINODE_DNS_TOKEN_FOR_BOOTSTRAP"] == "" {
			set["LINODE_DNS_TOKEN_FOR_BOOTSTRAP"] = dnsPlaceholder
		}
	}
	for k, v := range set {
		env[k] = v
	}
	if llz == "" {
		return nil, fmt.Errorf("no llz binary path")
	}
	return env, nil
}
