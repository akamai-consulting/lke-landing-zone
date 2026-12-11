// Package credguide is where to create each credential and what to grant it:
// the pre-filled creation links and the permission notes an operator reads
// while minting a token.
//
// IT CAME OUT OF verbs/onboard, where `llz tokens` and the `llz secrets gather`
// catalog were its only readers. `llz ci e2e-local` needed the same advice for
// the same credentials, and the alternative was an eighth copy of guidance
// whose drift pat_guidance_drift_test.go exists to catch: OPENBAO_SECRETS_WRITE_
// TOKEN's permission advice has already gone stale three times across seven
// carriers. One home, every reader.
package credguide

import "net/url"

// Guide is where to create one credential and what to grant it.
type Guide struct {
	// URL is the page to mint it on, pre-filled where the provider supports it.
	URL string
	// Note is the permission advice, "" when the page says it all.
	Note string
}

// For returns name's guidance, and false for a credential with none (a
// generated value, a plain setting). Links leave the resource owner unset: the
// operator picks it, and the note says which repository to select.
func For(name string) (Guide, bool) {
	g, ok := guides()[name]
	return g, ok
}

func guides() map[string]Guide {
	return map[string]Guide{
		"LINODE_API_TOKEN": {
			URL:  LinodeTokensURL,
			Note: "Personal Access Token, Read/Write on Linodes, VPCs, Object Storage, Firewalls, Kubernetes. Expiry ≤ 90 days.",
		},
		"OPENBAO_SECRETS_WRITE_TOKEN": {
			URL:  GHFineGrainedSecretsWriteURL("llz-openbao-secrets-write", ""),
			Note: "Fine-grained PAT, Actions: write + ENVIRONMENTS: write + SECRETS: write (set Resource owner to your org, then Only select repositories: your instance repo) — or a classic repo+workflow PAT, which carries all three. The two secret permissions are NOT interchangeable and this token needs both: Environments governs the infra-<env> secrets CI writes back, Secrets governs the repo-level HARBOR_* secrets the in-cluster harbor-robot-provisioner publishes. You must ALSO be Environment admin on every infra-<env> environment.",
		},
		"APL_VALUES_REPO_TOKEN": {
			URL:  GHFineGrainedTokenURL("llz-apl-values-repo", "", "apl-core values repo (otomi.git) + argocd repo Secrets"),
			Note: "Fine-grained PAT (Contents: write pre-filled) → set Resource owner to your org, then Only select repositories: your instance repo. The in-cluster Gitea is obsoleted; this is the only values-repo credential.",
		},
		"E2E_DISPATCH_TOKEN": {
			URL:  GHFineGrainedDispatchURL("llz-e2e-dispatch", ""),
			Note: "Fine-grained PAT, " + DispatchFineGrainedPerms + " (Only select repositories: the e2e instance repo) — or a classic PAT with scopes repo + workflow: " + GHTokenURL("repo,workflow", "llz-e2e-dispatch"),
		},
		"TF_STATE_ACCESS_KEY": {URL: LinodeObjKeysURL},
		"TF_STATE_SECRET_KEY": {URL: LinodeObjKeysURL},
		"TF_VAR_github_token": {
			URL:  GHTokenURL("repo", "llz-acl-inventory-read"),
			Note: "Read-only on the inventory repo (a fine-grained 'Contents: read' token also works).",
		},
		"LINODE_DNS_TOKEN": {
			URL:  LinodeTokensURL,
			Note: "Domains: Read/Write ONLY — narrower than LINODE_API_TOKEN. Cluster reaches a working state without it; ACME certs fail until provisioned.",
		},
		"TF_STATE_BUCKET":   {URL: LinodeBucketsURL},
		"TF_STATE_ENDPOINT": {URL: LinodeBucketsURL},
	}
}

// Provider link builders. GitHub honors ?scopes=&description= on the new-token
// page; Linode does not, so those link to the right page with scopes printed.
const (
	LinodeTokensURL  = "https://cloud.linode.com/profile/tokens"
	LinodeObjKeysURL = "https://cloud.linode.com/object-storage/access-keys"
	LinodeBucketsURL = "https://cloud.linode.com/object-storage/buckets"
)

func GHTokenURL(scopes, desc string) string {
	return "https://github.com/settings/tokens/new?scopes=" + scopes + "&description=" + desc
}

// GHFineGrainedTokenURL builds a template URL for the fine-grained PAT creation
// page (github.blog/changelog/2025-08-26). It pre-fills the token name,
// description, resource owner (target_name), a 90-day expiry (matches the
// ≤90-day rotation policy in runbooks/linode-credential-rotation.md), and the
// Contents: write repository permission apl-operator needs. GitHub does NOT
// support pre-selecting WHICH repository via URL params, so the caller's note
// must tell the operator to pick the specific repo under "Only select
// repositories". owner may be "" (the operator then picks the resource owner).
func GHFineGrainedTokenURL(name, owner, desc string) string {
	q := url.Values{}
	q.Set("name", name)
	if desc != "" {
		q.Set("description", desc)
	}
	if owner != "" {
		q.Set("target_name", owner)
	}
	q.Set("expires_in", "90")
	q.Set("contents", "write")
	return "https://github.com/settings/personal-access-tokens/new?" + q.Encode()
}

// DispatchFineGrainedPerms is the permission set an operator is told to switch on,
// kept beside the query string that pre-fills them so the sentence and the URL
// cannot drift. TestDispatchTokenPromptNamesPullRequests reads it.
const DispatchFineGrainedPerms = "Contents + Actions + Workflows + Pull requests: Read and write"

// GHFineGrainedDispatchURL builds a fine-grained PAT creation URL pre-filled for
// the e2e dispatch token: name, resource owner, 90-day expiry, and the four
// repository permissions the e2e run needs — Contents (force-push the
// instantiated tree), Actions (workflow_dispatch + watch the runs), Workflows
// (the force-push rewrites .github/workflows/*), and Pull requests (the PR-gate
// probe opens a throwaway PR to prove the instance's pull_request-gated CI
// actually runs). GitHub can't pre-select WHICH repository via query, so the
// caller tells the operator to pick it under "Only select repositories". Unknown
// perm keys are harmlessly ignored by GitHub, so the operator confirms the
// toggles on the page anyway.
//
// PULL REQUESTS WAS ADDED LATE, AND THE WAY IT WAS MISSED IS THE POINT. The verb
// that needs it shipped with both workflow files DESCRIBING the new scope while
// this function — the one that actually MINTS the token — went on offering
// three. A token minted here would have passed the presence check and then died
// at `gh pr create` with "Resource not accessible by integration", which is the
// exact failure the new scope was documented to prevent. Two places state this
// contract and only one of them is executable: keep them together.
func GHFineGrainedDispatchURL(name, owner string) string {
	q := url.Values{}
	q.Set("name", name)
	if owner != "" {
		q.Set("target_name", owner)
	}
	q.Set("expires_in", "90")
	q.Set("contents", "write")
	q.Set("actions", "write")
	q.Set("workflows", "write")
	q.Set("pull_requests", "write")
	return "https://github.com/settings/personal-access-tokens/new?" + q.Encode()
}

// GHFineGrainedSecretsWriteURL builds a fine-grained PAT creation URL pre-filled
// for OPENBAO_SECRETS_WRITE_TOKEN: name, resource owner, 90-day expiry, and the
// repository permissions CI's `gh secret set --env` needs. GitHub can't
// pre-select WHICH repository via query, so the caller tells the operator to
// pick it under "Only select repositories". owner may be "" (the operator then
// picks the resource owner). A classic repo+workflow PAT also works; this is the
// least-privilege option.
//
// BOTH SECRET PERMISSIONS, because this PAT has two consumers and they do not
// share a grant. The history here is a correction of a correction, so it is
// written out in full — the next reader will otherwise re-derive half of it and
// delete the other half, which is exactly what happened once already.
//
// ENVIRONMENTS: WRITE is what the BUILD needs. This pre-fill originally requested
// Actions + Secrets: write, which reads right and is not enough: the fine-grained
// "Secrets" permission covers only repo-level Actions secrets
// (/repos/{o}/{r}/actions/secrets/...), while every secret For() guides is
// destined for an infra-<env> ENVIRONMENT secret, and those endpoints — including
// the public-key GET that `gh secret set` must make before it can encrypt
// anything — sit under "Environments". A PAT minted from that link authenticated
// fine, passed every preflight, and 403'd on the first environment-secret write
// of a first-ever bootstrap.
//
// SECRETS: WRITE IS BACK, for a consumer that did not exist when it was removed.
// `llz ci bao-seed-all` seeds this same PAT to secret/infra/github-dispatch-token;
// ESO syncs it into harbor/harbor-provisioner-gh-token; the in-cluster
// harbor-robot-provisioner CronJob then reads and writes REPO-level secrets with
// it (HARBOR_ROBOT_NAME, HARBOR_PASSWORD, HARBOR_PULL_*) — the channel a standby
// peer seeds its own Harbor robots from. Without the grant that CronJob 403s
// every five minutes, forever, and `llz ci converge` hard-fails the bootstrap on
// the failed Jobs it leaves in the harbor namespace ~35 minutes into a run.
//
// So the rule is not "Environments, NOT Secrets" — that sentence is true of the
// environment-secret writes it was written about and false as a description of
// this credential. It needs BOTH, and dropping either one produces a token that
// authenticates, probes valid, and fails somewhere the operator is not looking.
// tokenprobe's capability checks now verify each grant separately, so a PAT
// missing one of them is caught by `llz doctor` rather than by an outage.
//
// Actions: write stays (the token is also used for workflow dispatch).
func GHFineGrainedSecretsWriteURL(name, owner string) string {
	q := url.Values{}
	q.Set("name", name)
	if owner != "" {
		q.Set("target_name", owner)
	}
	q.Set("expires_in", "90")
	q.Set("actions", "write")
	q.Set("environments", "write")
	q.Set("secrets", "write")
	return "https://github.com/settings/personal-access-tokens/new?" + q.Encode()
}

// SecretsWritePATLabel is the on-screen choice an operator reads while pasting
// OPENBAO_SECRETS_WRITE_TOKEN — the fifth copy of this credential's permission
// advice, and the one that was last to be corrected.
//
// A NAMED FUNCTION SO A GATE CAN SEE IT. It was an inline literal in a call
// three frames deep, which is reachable by grep and by review and by nothing
// else; the drift class it belongs to has now been caught twice by human reading
// and never by CI. Hoisting it costs one function and puts it inside
// pat_guidance_drift_test.go's reach with the other four.
func SecretsWritePATLabel(instanceRepo string) string {
	return "fine-grained, recommended (Actions: write + Environments: write + Secrets: write; " +
		"Only select repositories: " + instanceRepo + ")"
}
