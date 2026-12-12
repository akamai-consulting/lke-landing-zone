package credguide

import (
	"net/url"
	"strings"
	"testing"
)

// Every guide links somewhere real; an unknown name has none.
func TestEveryGuideHasALink(t *testing.T) {
	gs := guides()
	if len(gs) < 8 {
		t.Fatalf("only %d guides — this test would be vacuous", len(gs))
	}
	for name, g := range gs {
		u, err := url.Parse(g.URL)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			t.Errorf("%s: link %q is not an https URL", name, g.URL)
		}
		if got, ok := For(name); !ok || got != g {
			t.Errorf("%s: For disagrees with the table", name)
		}
	}
	if _, ok := For("NOT_A_CREDENTIAL"); ok {
		t.Error("For invented guidance for an unknown name")
	}
}

// The dispatch note offers both token kinds, with the same permission sentence
// the fine-grained link pre-fills.
func TestDispatchGuideOffersBothKinds(t *testing.T) {
	g, _ := For("E2E_DISPATCH_TOKEN")
	if !strings.Contains(g.Note, DispatchFineGrainedPerms) || !strings.Contains(g.Note, "github.com/settings/tokens/new?scopes=repo,workflow") {
		t.Errorf("dispatch note = %q", g.Note)
	}
	q, _ := url.Parse(g.URL)
	for _, p := range []string{"contents", "actions", "workflows", "pull_requests"} {
		if q.Query().Get(p) != "write" {
			t.Errorf("dispatch link does not pre-fill %s: write: %s", p, g.URL)
		}
	}
}
