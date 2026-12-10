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

	"github.com/akamai-consulting/lke-landing-zone/tools/internal/shared/tfenc"
)

// HTTPFunc performs a GET (or HEAD when head is set) and returns the status
// and body. Errors are transport errors only; a 404 is a status, not an error.
type HTTPFunc func(ctx context.Context, method, url string, headers map[string]string) (status int, body []byte, err error)

// PreflightDeps are the seams Preflight reads the world through.
type PreflightDeps struct {
	LookPath func(string) (string, error)
	HTTP     HTTPFunc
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
			Fix:  []string{"Use the repo slug, not a URL and without .git, e.g. akamai-consulting/lke-landing-zone-example."},
		})
	}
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
			What: "commit " + short(c.SHA) + " is not on github.com/" + c.UpstreamOrg + "/lke-landing-zone",
			Fix:  []string{pushFix},
		})
	default:
		if c.Lane == LanePlatform {
			res.Problems = append(res.Problems, imageProblems(ctx, d.HTTP, c, branch)...)
		}
	}
	return res
}

func commitOnGitHub(ctx context.Context, h HTTPFunc, org, sha string) (bool, error) {
	url := fmt.Sprintf("https://api.github.com/repos/%s/lke-landing-zone/commits/%s", org, sha)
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
			fmt.Sprintf("Build it on GitHub (public repo, so no billed minutes): gh workflow run build-images.yml --repo %s/lke-landing-zone --ref %s -f image=llz -f sha=%s",
				c.UpstreamOrg, branchOr(branch), c.SHA),
			"Wait for it: gh run watch --repo " + c.UpstreamOrg + "/lke-landing-zone  — then re-run. Kyverno only admits an image that workflow signed, so a local build cannot stand in.",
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
	return []Problem{{What: fmt.Sprintf("ghcr.io answered HTTP %d for %s:%s", status, repo, tag), Fix: []string{"Re-run; if it persists, check https://github.com/" + c.UpstreamOrg + "/lke-landing-zone/pkgs/container/llz"}}}
}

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
