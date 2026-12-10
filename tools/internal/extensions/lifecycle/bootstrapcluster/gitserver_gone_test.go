package bootstrapcluster

import (
	"strings"
	"testing"
	"time"
)

// apl-core >= 6.5 removes its in-cluster git-server once the values repo is
// external (apl-core #3718, values-change 75) — which LLZ's migration makes it.
// Only a DEFINITE NotFound may count as gone: anything else is not evidence, and
// discarding the source on it would break a re-seed that could have worked.
func TestAplGitServerGone(t *testing.T) {
	cases := []struct {
		name string
		out  string
		ok   bool
		want bool
	}{
		{"service present", "service/git-server", true, false},
		{"NotFound", `Error from server (NotFound): services "git-server" not found`, false, true},
		{"namespace gone", `Error from server (NotFound): namespaces "git-server" not found`, false, true},
		{"apiserver blip is not evidence", "Unable to connect to the server: dial tcp: i/o timeout", false, false},
		{"RBAC denial is not evidence", `Error from server (Forbidden): services "git-server" is forbidden`, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := bootstrapDeps{kubectl: func(args ...string) (string, bool) {
				if line := strings.Join(args, " "); line != "-n git-server get service git-server -o name" {
					t.Errorf("probed %q, want the git-server Service in the git-server namespace", line)
				}
				return c.out, c.ok
			}}
			if got := aplGitServerGone(d); got != c.want {
				t.Errorf("aplGitServerGone = %v, want %v", got, c.want)
			}
		})
	}
}

// The re-seed path on a cluster whose git-server is gone must hand the Job an
// EMPTY source, so the Job's existing "no in-cluster source" refusal fires at
// once when the branch is missing — instead of polling a Service that will never
// return for the whole migration budget. Drives the real migrate function and
// reads the Secret it actually applies.
func TestMigrateAplValues_ReseedDropsSourceWhenGitServerGone(t *testing.T) {
	const gh, dst = "https://github.com/acme/instance.git", "apl-primary"
	cur := aplGitConfig{repoURL: gh, branch: dst, username: "x-access-token", password: "tok",
		cloneCmd: "https://otomi-admin:gitea-pw@git.lke1.akamai-apl.net/otomi/values.git"}

	for _, tc := range []struct {
		name       string
		svcOut     string
		svcOK      bool
		wantSource bool
	}{
		{"git-server gone", `Error from server (NotFound): services "git-server" not found`, false, false},
		{"git-server present", "service/git-server", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var secret string
			d := bootstrapDeps{
				kubectl: func(args ...string) (string, bool) {
					line := strings.Join(args, " ")
					switch {
					case strings.Contains(line, "get service git-server"):
						return tc.svcOut, tc.svcOK
					case strings.Contains(line, "conditions"):
						return "True", true // the Job completes
					}
					return "", true
				},
				apply: func(y, _ string, _ bool) (string, bool) {
					if strings.Contains(y, "kind: Secret") {
						secret = y
					}
					return "", true
				},
				now:   time.Now,
				sleep: func(time.Duration) {},
			}
			_ = migrateAplValuesToGitHub(d, cur, gh, dst, []string{"harbor"}, "pat")
			if secret == "" {
				t.Fatal("no migration Secret was applied")
			}
			hasSource := !strings.Contains(secret, "SRC_URL: ''")
			if hasSource != tc.wantSource {
				t.Errorf("SRC_URL populated = %v, want %v; Secret:\n%s", hasSource, tc.wantSource, secret)
			}
		})
	}
}
