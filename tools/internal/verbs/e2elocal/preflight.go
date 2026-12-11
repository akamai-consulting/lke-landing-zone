package e2elocal

// preflight.go — every reason the run cannot start, found before it starts.
//
// Credentials and tools are in creds.go. What is here are the preconditions
// that live OUTSIDE this machine, and that a laptop run is most likely to trip
// over because CI satisfied them implicitly:
//
//   - THE COMMIT MUST BE ON GITHUB. The rendered Terraform roots source their
//     modules from github.com/<org>/lke-landing-zone at ?ref=<sha>, and the
//     cluster's Argo CD fetches the template at that sha too. CI runs on a
//     pushed commit by construction; a laptop usually is not.
//   - (platform) THE SIGNED llz IMAGE MUST EXIST. Kyverno admits the in-cluster
//     llz image only if build-images.yml on GitHub signed it. A laptop cannot
//     produce that signature, so the image has to have been built there — and
//     the template repo is public, so that build costs nothing.
//
// It never mutates anything and is safe to run any number of times.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/akamai-consulting/lke-landing-zone/tools/internal/shared/envreq"
	"github.com/akamai-consulting/lke-landing-zone/tools/internal/shared/templateid"
	"github.com/akamai-consulting/lke-landing-zone/tools/internal/shared/tfenc"
	"github.com/akamai-consulting/lke-landing-zone/tools/internal/shared/tokenprobe"
)

// HTTPFunc performs a GET (or HEAD when head is set) and returns the status
// and body. Errors are transport errors only; a 404 is a status, not an error.
type HTTPFunc func(ctx context.Context, method, url string, headers map[string]string) (status int, body []byte, err error)

// ProbeFunc asks whether each credential that has a value WORKS — authenticates,
// and holds the grants the run uses. secrets and vars are split as envreq splits
// them. The real one is llz doctor's (DoctorProbe); tests pass a fake.
type ProbeFunc func(reqs []envreq.Requirement, secrets, vars map[string]string, cc tokenprobe.CapContext) (map[string]tokenprobe.TokenValidity, map[string][]tokenprobe.CapabilityResult)

// PreflightDeps are the seams Preflight reads the world through.
type PreflightDeps struct {
	LookPath func(string) (string, error)
	HTTP     HTTPFunc
	Probe    ProbeFunc
}

// PreflightResult is everything that is wrong, all at once.
type PreflightResult struct {
	Tools    []Tool
	Missing  []Gap
	Optional []Gap
	Problems []Problem
	// Warnings do not block the run.
	Warnings []string
}

// OK reports whether the run may start.
func (p PreflightResult) OK() bool {
	return len(p.Tools) == 0 && len(p.Missing) == 0 && len(p.Problems) == 0
}

var repoSlug = regexp.MustCompile(`^[A-Za-z0-9]+(-[A-Za-z0-9]+)*/[A-Za-z0-9][A-Za-z0-9._-]*$`)

// Preflight checks lane's requirements. branch names the operator's current
// branch, for the push instructions; dirty reports uncommitted changes.
func Preflight(ctx context.Context, c Config, get func(string) string, branch string, dirty bool, d PreflightDeps) PreflightResult {
	c = c.withDefaults()
	var res PreflightResult
	res.Tools = MissingTools(c.Lane, d.LookPath)
	res.Missing, res.Optional = Check(c.Lane, get)

	if p := get("TF_STATE_ENCRYPTION_PASSPHRASE"); p != "" {
		if _, err := tfenc.Build(tfenc.Config{Passphrase: p, KeyName: get("TF_STATE_ENCRYPTION_KEY_NAME")}); err != nil {
			res.Problems = append(res.Problems, Problem{
				What: "TF_STATE_ENCRYPTION_PASSPHRASE is not usable: " + err.Error(),
				Fix:  []string{"Use 16+ characters from A-Z a-z 0-9 + / = _ -, e.g. openssl rand -base64 32 (unless existing state needs its original passphrase)."},
			})
		}
	}
	if c.Lane == LanePlatform && c.InstanceRepo != "" && !repoSlug.MatchString(c.InstanceRepo) {
		res.Problems = append(res.Problems, Problem{
			What: fmt.Sprintf("E2E_INSTANCE_REPO %q is not <owner>/<name>", c.InstanceRepo),
			Fix:  []string{"Use the repo slug, not a URL and without .git, e.g. " + templateid.ExampleRepo() + "."},
		})
	}
	res.Problems, res.Warnings = probeTokens(c, get, d.Probe, res.Problems, res.Warnings)
	if dirty {
		res.Warnings = append(res.Warnings,
			"the working tree has uncommitted changes; the run tests commit "+short(c.SHA)+" exactly as pushed, not your edits")
	}

	pushFix := fmt.Sprintf("Push it: git push origin HEAD:refs/heads/%s  (the template repo is where the instance's Terraform modules and Argo CD read the commit from).", branchOr(branch))
	switch onGitHub, err := commitOnGitHub(ctx, d.HTTP, c.UpstreamOrg, c.SHA); {
	case err != nil:
		res.Problems = append(res.Problems, Problem{
			What: "could not confirm commit " + short(c.SHA) + " is on github.com: " + err.Error(),
			Fix:  []string{"Check your network, then re-run. " + pushFix},
		})
	case !onGitHub:
		res.Problems = append(res.Problems, Problem{
			What: "commit " + short(c.SHA) + " is not on github.com/" + templateRepo(c.UpstreamOrg),
			Fix:  []string{pushFix},
		})
	default:
		if c.Lane == LanePlatform {
			res.Problems = append(res.Problems, imageProblems(ctx, d.HTTP, c, branch)...)
		}
	}
	return res
}

// probeTokens runs llz doctor's validity and scope probes over the lane's
// credentials. PRESENCE IS NOT ENOUGH: a set-but-expired or under-scoped token
// otherwise passes this preflight and is caught only by the plan's own
// `llz ci validate-tokens` — after copier has run and, on the platform lane,
// after the instance repo has been force-pushed. Here it costs seconds.
//
// What doctor and CI would refuse, this refuses: an invalid token, and a
// REQUIRED one denied a grant. Expiry warnings and an optional token's denial
// are warnings, as in doctor.
func probeTokens(c Config, get func(string) string, probe ProbeFunc, problems []Problem, warnings []string) ([]Problem, []string) {
	reqs := Requirements(c.Lane)
	secrets, vars := map[string]string{}, map[string]string{}
	required := map[string]bool{}
	for _, r := range reqs {
		required[r.Name] = r.Required
		v := get(r.Name)
		if v == "" {
			continue
		}
		if r.Secret {
			secrets[r.Name] = v
		} else {
			vars[r.Name] = v
		}
	}
	cc := tokenprobe.CapContext{Region: c.Env}
	if c.Lane == LanePlatform {
		cc.Repo = c.InstanceRepo
	}
	validity, caps := probe(reqs, secrets, vars, cc)
	for _, r := range reqs {
		switch tv, ok := validity[r.Name]; {
		case !ok:
		case tv.Status == tokenprobe.VInvalid:
			problems = append(problems, Problem{
				What: fmt.Sprintf("%s is set but does not work: %s", r.Name, tv.Detail),
				Fix:  append([]string{"Replace it, then re-run."}, fixFor(r.Name)...),
			})
		case tv.Status == tokenprobe.VWarn:
			warnings = append(warnings, r.Name+": "+tv.Detail)
		}
		for _, cr := range caps[r.Name] {
			if cr.Status != tokenprobe.CapDenied {
				continue
			}
			what := fmt.Sprintf("%s cannot %s: %s", r.Name, cr.Op, cr.Detail)
			if !required[r.Name] {
				warnings = append(warnings, what)
				continue
			}
			fix := []string{tokenprobe.CapabilityHint(r.Name, cr.Op)}
			if fix[0] == "" {
				fix = fixFor(r.Name)
			}
			problems = append(problems, Problem{What: what, Fix: fix})
		}
	}
	return problems, warnings
}

func commitOnGitHub(ctx context.Context, h HTTPFunc, org, sha string) (bool, error) {
	url := fmt.Sprintf("https://api.github.com/repos/%s/commits/%s", templateRepo(org), sha)
	status, _, err := h(ctx, http.MethodGet, url, map[string]string{"Accept": "application/vnd.github+json"})
	if err != nil {
		return false, err
	}
	switch status {
	case http.StatusOK:
		return true, nil
	case http.StatusNotFound, http.StatusUnprocessableEntity:
		return false, nil
	}
	return false, fmt.Errorf("GitHub answered HTTP %d", status)
}

// imageProblems checks the in-cluster llz image for this sha exists on GHCR.
// Anonymous pull token, then a manifest HEAD — the same two calls a container
// runtime makes, so "exists here" means "pullable by the cluster".
func imageProblems(ctx context.Context, h HTTPFunc, c Config, branch string) []Problem {
	repo := c.UpstreamOrg + "/llz"
	tag := "sha-" + c.SHA
	build := Problem{
		What: "the signed in-cluster image ghcr.io/" + repo + ":" + tag + " does not exist",
		Fix: []string{
			fmt.Sprintf("Build it on GitHub (public repo, so no billed minutes): gh workflow run build-images.yml --repo %s --ref %s -f image=llz -f sha=%s",
				templateRepo(c.UpstreamOrg), branchOr(branch), c.SHA),
			"Wait for it: gh run watch --repo " + templateRepo(c.UpstreamOrg) + "  — then re-run. Kyverno only admits an image that workflow signed, so a local build cannot stand in.",
		},
	}
	status, body, err := h(ctx, http.MethodGet, "https://ghcr.io/token?scope=repository:"+repo+":pull&service=ghcr.io", nil)
	if err != nil || status != http.StatusOK {
		return []Problem{{What: fmt.Sprintf("could not get a GHCR pull token for %s (status %d, %v)", repo, status, err), Fix: []string{"Check your network, then re-run."}}}
	}
	var tok struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &tok); err != nil || tok.Token == "" {
		return []Problem{{What: "GHCR returned no pull token for " + repo, Fix: []string{"Check your network, then re-run."}}}
	}
	status, _, err = h(ctx, http.MethodHead, "https://ghcr.io/v2/"+repo+"/manifests/"+tag, map[string]string{
		"Authorization": "Bearer " + tok.Token,
		"Accept": strings.Join([]string{
			"application/vnd.oci.image.index.v1+json",
			"application/vnd.docker.distribution.manifest.list.v2+json",
			"application/vnd.oci.image.manifest.v1+json",
			"application/vnd.docker.distribution.manifest.v2+json",
		}, ", "),
	})
	switch {
	case err != nil:
		return []Problem{{What: "could not query ghcr.io for " + repo + ":" + tag + ": " + err.Error(), Fix: []string{"Check your network, then re-run."}}}
	case status == http.StatusOK:
		return nil
	case status == http.StatusNotFound:
		return []Problem{build}
	}
	return []Problem{{What: fmt.Sprintf("ghcr.io answered HTTP %d for %s:%s", status, repo, tag), Fix: []string{"Re-run; if it persists, check https://github.com/" + templateRepo(c.UpstreamOrg) + "/pkgs/container/llz"}}}
}

// templateRepo is the template's owner/name under org. The name is templateid's,
// so a renamed template cannot leave a stale copy here.
func templateRepo(org string) string { return org + "/" + templateid.Name }

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func branchOr(b string) string {
	if b == "" || b == "HEAD" {
		return "<your-branch>"
	}
	return b
}
