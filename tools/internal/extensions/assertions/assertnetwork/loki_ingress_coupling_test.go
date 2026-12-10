package assertnetwork

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// TestDeniedTargetIsAdmittedAtItsOwnIngress holds the netpol check's denied
// target and llz-cluster-foundation's Loki-gateway ingress allow together.
//
// The check proves EGRESS enforcement by watching a dial to Loki's gateway fail.
// apl-core v6.5 put ingress NetworkPolicies on every Loki pod, so unless the
// probe's scratch namespace is admitted at the gateway, the dial fails at the
// TARGET and the check passes having exercised nothing. This reads the chart's
// real values and this package's real constants, so renaming either side —
// the scratch namespace, the target's namespace, or dropping the entry — fails
// here instead of quietly making the gate vacuous on a live cluster.
func TestDeniedTargetIsAdmittedAtItsOwnIngress(t *testing.T) {
	root := repoRootForCouplingTest(t)
	raw, err := os.ReadFile(filepath.Join(root, "kubernetes-charts", "llz-cluster-foundation", "values.yaml"))
	if err != nil {
		t.Fatalf("read foundation values: %v", err)
	}
	var v struct {
		NetworkPolicies struct {
			LokiGatewayIngress struct {
				Enabled   bool   `json:"enabled"`
				Namespace string `json:"namespace"`
				From      []struct {
					Namespace string            `json:"namespace"`
					PodLabels map[string]string `json:"podLabels"`
				} `json:"from"`
			} `json:"lokiGatewayIngress"`
		} `json:"networkPolicies"`
	}
	if err := yaml.Unmarshal(raw, &v); err != nil {
		t.Fatalf("parse foundation values: %v", err)
	}
	li := v.NetworkPolicies.LokiGatewayIngress
	if !li.Enabled {
		t.Fatal("networkPolicies.lokiGatewayIngress is disabled by default — on apl-core >= 6.5 the netpol " +
			"check's denied dial is then refused by Loki's own ingress policy, and the check passes vacuously")
	}
	if got := serviceNamespaceOf(netEnforceDeniedTarget); got != li.Namespace {
		t.Fatalf("the denied target %q lives in namespace %q, but the ingress allow is written into %q — "+
			"it admits the probe at a gateway the check does not dial", netEnforceDeniedTarget, got, li.Namespace)
	}
	if !strings.HasPrefix(netEnforceDeniedTarget, "loki-gateway.") {
		t.Fatalf("the denied target %q is no longer Loki's gateway — re-derive whether anything at that target "+
			"refuses ingress on its own, then update this coupling", netEnforceDeniedTarget)
	}
	for _, f := range li.From {
		if f.Namespace == netEnforceNamespace {
			if len(f.PodLabels) != 0 {
				t.Errorf("the probe namespace is admitted only for pods labelled %v, which the probe pod does not "+
					"carry — admit the whole namespace", f.PodLabels)
			}
			return
		}
	}
	t.Fatalf("networkPolicies.lokiGatewayIngress.from does not admit %q — Loki's ingress policy would block the "+
		"netpol check's denied dial before the probe's own egress policy is ever tested", netEnforceNamespace)
}

// repoRootForCouplingTest walks up to the repo root (the dir holding
// kubernetes-charts/), so the test is independent of where `go test` runs.
func repoRootForCouplingTest(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		if _, err := os.Stat(filepath.Join(dir, "kubernetes-charts", "llz-cluster-foundation")); err == nil {
			return dir
		}
		dir = filepath.Dir(dir)
	}
	t.Skip("repo root (kubernetes-charts/) not found — running outside a source checkout")
	return ""
}
