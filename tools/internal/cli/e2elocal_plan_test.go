package cli

// e2elocal_plan_test.go — every `llz` command the local e2e replays must exist,
// with every flag it passes.
//
// The plan is 120+ hand-transcribed command lines from four workflows. A typo
// in one — a verb that was renamed, a flag that was dropped — would otherwise
// surface forty minutes into a run, with a cluster up and billing. It lives in
// package cli because that is where the real command tree is built.

import (
	"os"
	"strings"
	"testing"

	"github.com/akamai-consulting/lke-landing-zone/tools/internal/verbs/e2elocal"
)

func TestE2ELocalPlanCommandsExistWithTheirFlags(t *testing.T) {
	root := newRootCmd()
	for _, cfg := range []e2elocal.Config{
		{Lane: e2elocal.LaneInfra, SHA: "0123456789abcdef0123456789abcdef01234567", TemplateRoot: "/t"},
		{Lane: e2elocal.LanePlatform, SHA: "0123456789abcdef0123456789abcdef01234567", TemplateRoot: "/t",
			InstanceRepo: "o/r", DestroyData: true},
	} {
		seen := 0
		for _, st := range e2elocal.Plan(cfg) {
			for _, argv := range [][]string{st.Argv, st.PipeTo} {
				if len(argv) == 0 || argv[0] != "llz" {
					continue
				}
				seen++
				args := make([]string, 0, len(argv)-1)
				for _, a := range argv[1:] {
					// ${VAR} is filled at run time. "1" parses as a string and as
					// an int, so it stands in for either.
					args = append(args, os.Expand(a, func(string) string { return "1" }))
				}
				// Global flags precede the verb in the plan (`llz --yes ci …`).
				for len(args) > 0 && strings.HasPrefix(args[0], "--") {
					if f := root.PersistentFlags().Lookup(strings.TrimPrefix(args[0], "--")); f == nil {
						t.Errorf("%s: unknown global flag %s", st.Name, args[0])
					}
					args = args[1:]
				}
				cmd, rest, err := root.Find(args)
				if err != nil || cmd == root {
					t.Errorf("%s (%s lane): no command for %q: %v", st.Name, cfg.Lane, strings.Join(args, " "), err)
					continue
				}
				if err := cmd.ParseFlags(rest); err != nil {
					t.Errorf("%s (%s lane): `%s` rejects its flags %q: %v", st.Name, cfg.Lane, cmd.CommandPath(), rest, err)
				}
			}
		}
		if seen < 40 {
			t.Fatalf("%s lane: only %d llz commands found — did the plan shrink?", cfg.Lane, seen)
		}
	}
}
