package e2elocal

// funcs.go — the steps that are a few lines of file I/O in a workflow and are
// done in-process here rather than in a shell.

import (
	"errors"
	"os"
	"path/filepath"
)

// escapeHatchManifest is byte-for-byte the probe e2e-instantiate.yml:511-532
// writes. assert-suite's instance-custom lane looks for an Application that
// syncs it; the name must match that assertion's default (llz-e2e-custom).
const escapeHatchManifest = `# release-e2e escape-hatch probe: a trivial, health-inert resource the
# instance-custom ApplicationSet must generate + sync. Deliberately no
# ` + "`namespace:`" + ` — Argo applies it into the generated App's destination
# namespace (the directory basename, llz-e2e-custom).
apiVersion: v1
kind: ConfigMap
metadata:
  name: llz-e2e-escape-hatch
  labels:
    app.kubernetes.io/managed-by: llz-release-e2e
data:
  probe: "instance-custom escape hatch reached Synced+Healthy"
`

func seedEscapeHatch(r RunView) error {
	dir := filepath.Join(r.InstanceDir(), "kubernetes-custom", "namespaces", "llz-e2e-custom")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "configmap.yaml"), []byte(escapeHatchManifest), 0o644)
}

// noBootstrapErrors replays the bootstrap job's last step: bao-configure and
// bao-seed-all record soft failures as BOOTSTRAP_ERRORS=true in GITHUB_ENV and
// carry on, so the job can finish its other work; this is where they count.
func noBootstrapErrors(r RunView) error {
	if r.Get("BOOTSTRAP_ERRORS") == "true" {
		return errors.New("a bootstrap step recorded BOOTSTRAP_ERRORS=true; see its output above")
	}
	return nil
}
