package e2elocal

// steps.go — the e2e, as data.
//
// WHAT THIS IS A REPLAY OF. The GitHub release e2e (release-e2e-lane.yml) does
// its real work by DISPATCHING the instance's terraform.yml into a second repo
// and watching it: llz-terraform.yml's apply jobs, llz-bootstrap-openbao.yml's
// bootstrap job, a second "plan must be a no-op" dispatch, and the destroy jobs.
// Those run on that repo's runners, which is the cost this driver exists to
// avoid. Every one of their steps is already an `llz ci` verb, `tofu`, or
// `kubectl`, so the replay is the same commands in the same order, run here.
//
// EACH STEP NAMES THE WORKFLOW STEP IT REPLAYS (Src), so when a workflow changes
// the corresponding line here is findable, and a reviewer can check the two side
// by side. Steps that only exist on a runner — checkout, artifact upload, image
// pins, the Kyverno warn-only preflight — are omitted, and the omissions are
// listed in Omitted() so they are a decision on the record rather than a gap.
//
// THE PLAN IS PURE. Building it reads nothing and runs nothing; the runner
// executes it. That is what lets the tests pin order and conditions without a
// cluster, and what `--dry-run` prints.

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/akamai-consulting/lke-landing-zone/tools/internal/shared/templateid"
)

// Phase groups steps by what failure means for them.
type Phase string

const (
	PhaseInstantiate Phase = "instantiate" // local files, plus the push to GitHub (platform lane)
	PhaseProvision   Phase = "provision"   // creates Linode resources
	PhaseBootstrap   Phase = "bootstrap"   // OpenBao/APL on the new cluster (platform lane)
	PhaseReplan      Phase = "replan"      // a fresh plan must propose nothing
	PhaseTeardown    Phase = "teardown"    // destroy, always attempted once anything was created
)

// Step is one command.
type Step struct {
	// Name is what the run log prints.
	Name string
	// Src is the workflow step this replays, as file:job or file:line.
	Src   string
	Phase Phase
	// Dir is relative to the instance root; "" is the root itself.
	Dir string
	// Argv is the command. argv[0] "llz" runs THIS binary. ${NAME} is expanded
	// from the run's environment when the step starts, so a value an earlier
	// step produced (CLUSTER_ID, LKE_CLUSTER_ID, ...) is visible here.
	Argv []string
	// PipeTo, when set, receives Argv's stdout on its stdin
	// (`tofu show -json tfplan.bin | llz ci assert-upgrade-plan`).
	PipeTo []string
	// Env is added to this step only. Values are expanded like Argv. Use it
	// for secrets: Env is never printed.
	Env map[string]string
	// When, if set, must hold for the step to run. It sees the run's
	// environment and whether the run has failed.
	When func(r RunView) bool
	// Always runs the step even after an earlier step failed (GitHub's
	// `if: always()`). Teardown steps are always Always.
	Always bool
	// ContinueOnError records a failure without failing the run
	// (`continue-on-error: true`).
	ContinueOnError bool
	// Outputs maps a GITHUB_OUTPUT key this step writes to the run variable it
	// should become, so a later step can read it as ${VAR}.
	Outputs map[string]string
	// CaptureStdout, when set, stores the trimmed stdout in this run variable
	// (`NET="$(llz env vpc e2e)"`).
	CaptureStdout string
	// OkVar, when set, is set to "true" or "false" by whether the command
	// succeeded; such a step never fails the run (`if kubectl get …; then`).
	OkVar string
	// Mutates marks a step that may create cloud resources. Once one has
	// started, teardown is owed.
	Mutates bool
	// Func, when set, runs in-process instead of Argv.
	Func func(r RunView) error
}

// RunView is what a step's condition or in-process body may see.
type RunView interface {
	Get(name string) string
	Failed() bool
	InstanceDir() string
}

// Config is everything the plan depends on.
type Config struct {
	Lane Lane
	// Env is the deployment name (`llz env add <env>`), default defaultEnv.
	Env string
	// Region is the Linode region, default us-ord.
	Region string
	// ObjCluster is the Object Storage cluster, default us-ord-1.
	ObjCluster string
	// K8sVersion pins the LKE version; "" takes the compiled default.
	K8sVersion string
	// SHA is the template commit under test. It must be on github.com: the
	// rendered Terraform module sources and (platform) Argo CD fetch it there.
	SHA string
	// TemplateRoot is this checkout, the copier source.
	TemplateRoot string
	// InstanceRepo is <owner>/<name>; required for the platform lane.
	InstanceRepo string
	// UpstreamOrg owns the template repo and its GHCR packages.
	UpstreamOrg string
	// DestroyData also destroys the object-storage and databases roots. The
	// GitHub e2e keeps both between runs (it destroys module=cluster only).
	DestroyData bool
	// AllowAPLChartMajorDrift is forwarded to assert-suite.
	AllowAPLChartMajorDrift string
}

// defaultEnv is deliberately not the GitHub e2e's "e2e" — see the --env flag.
const defaultEnv = "e2e-local"

func (c Config) withDefaults() Config {
	if c.Env == "" {
		c.Env = defaultEnv
	}
	if c.Region == "" {
		c.Region = "us-ord"
	}
	if c.ObjCluster == "" {
		c.ObjCluster = "us-ord-1"
	}
	if c.UpstreamOrg == "" {
		c.UpstreamOrg = templateid.DefaultOrg
	}
	return c
}

const (
	dirCluster = "terraform-iac-bootstrap/cluster"
	dirVPC     = "terraform-iac-bootstrap/vpc"
	dirObj     = "terraform-iac-bootstrap/object-storage"
	dirDB      = "terraform-iac-bootstrap/databases"
)

// Plan is the run, in order. Teardown steps come last and run whenever a
// Mutates step has started, unless the operator asked to keep the cluster.
func Plan(c Config) []Step {
	c = c.withDefaults()
	var s []Step
	s = append(s, instantiate(c)...)
	s = append(s, provision(c)...)
	if c.Lane == LanePlatform {
		s = append(s, bootstrap(c)...)
	}
	s = append(s, replan(c)...)
	s = append(s, Teardown(c)...)
	return s
}

func llz(args ...string) []string { return append([]string{"llz"}, args...) }

func envIs(name, want string) func(RunView) bool {
	return func(r RunView) bool { return r.Get(name) == want }
}

func envSet(name string) func(RunView) bool {
	return func(r RunView) bool { return r.Get(name) != "" }
}

func and(fs ...func(RunView) bool) func(RunView) bool {
	return func(r RunView) bool {
		for _, f := range fs {
			if !f(r) {
				return false
			}
		}
		return true
	}
}

func failed(r RunView) bool { return r.Failed() }

// tfInit replays the terraform-init composite: render the roots, then init the
// module against the S3 backend. TF_ENCRYPTION and the AWS_* backend
// credentials are in the run environment.
func tfInit(c Config, phase Phase, module, stateKey string) []Step {
	if stateKey == "" {
		stateKey = module + "/" + c.Env + "/terraform.tfstate"
	}
	return []Step{
		{Name: "render tfvars + roots (" + module + ")", Src: "actions/terraform-init:85-94", Phase: phase,
			Argv: llz("render", c.Env, "--tfvars-only")},
		{Name: "tofu init (" + module + ")", Src: "actions/terraform-init:126-175", Phase: phase,
			Dir: "terraform-iac-bootstrap/" + module,
			Argv: []string{"tofu", "init", "-input=false",
				"-backend-config=bucket=${TF_STATE_BUCKET}",
				"-backend-config=key=" + stateKey,
				"-backend-config=region=us-east-1"}},
	}
}

// planSafe replays the assert-plan-safe composite.
func planSafe(phase Phase, dir, allowReplace string, reportOnly bool) Step {
	st := Step{Name: "plan must not destroy/replace live infrastructure (" + filepath.Base(dir) + ")",
		Src: "actions/assert-plan-safe:77-86", Phase: phase, Dir: dir,
		Argv:   []string{"tofu", "show", "-json", "tfplan.bin"},
		PipeTo: llz("ci", "assert-upgrade-plan", "--allow-replace", allowReplace)}
	if reportOnly {
		st.Env = map[string]string{"LLZ_ASSERT_PLAN_REPORT_ONLY": "true"}
	}
	return st
}

func instantiate(c Config) []Step {
	p := PhaseInstantiate
	repo := c.InstanceRepo
	if repo == "" {
		// The infra lane never pushes; copier still wants an <owner>/<name>.
		repo = "e2e-local/" + c.Env + "-instance"
	}
	addArgs := llz("env", "add", c.Env, "--region", c.Region, "--obj-cluster", c.ObjCluster)
	if c.K8sVersion != "" {
		addArgs = append(addArgs, "--k8s-version", c.K8sVersion)
	}
	s := []Step{
		{Name: "instantiate the template at the commit under test", Src: "e2e-instantiate.yml:397-498 (copier, as instance-test.sh does)", Phase: p,
			Dir: "..", // the instance directory does not exist yet
			Argv: []string{"copier", "copy", "--trust", "--defaults", "--vcs-ref", c.SHA,
				"-d", "llz_version=" + c.SHA,
				"-d", "instance_repo=" + repo,
				"-d", "upstream_org=" + c.UpstreamOrg,
				"-d", "llz_image_ref=ghcr.io/" + c.UpstreamOrg + "/llz:sha-" + c.SHA,
				c.TemplateRoot, "${E2E_INSTANCE_DIR}"}},
		{Name: "scaffold the e2e deployment", Src: "e2e-instantiate.yml:256-395", Phase: p, Argv: addArgs},
		{Name: "spec: instance.repo", Src: "e2e-instantiate.yml:256-395", Phase: p, Argv: llz("spec", "set", "instance.repo="+repo)},
		{Name: "spec: objLabelPrefix", Src: "e2e-instantiate.yml:256-395", Phase: p, Argv: llz("spec", "set", "instance.objLabelPrefix=llz-e2e")},
		{Name: "env: bootstrap revision + broad-PAT rotator", Src: "e2e-instantiate.yml:256-395", Phase: p,
			Argv: llz("env", "set", c.Env, "cluster.bootstrap.appsRepoRevision=main",
				"components.broadPatRotator.enabled=true",
				"components.broadPatRotator.broadPATLabel=llz-"+c.Env+"-broad-pat",
				"components.broadPatRotator.broadPATDeployments="+c.Env)},
		{Name: "env: argo workflows + cluster health", Src: "e2e-instantiate.yml:256-395", Phase: p,
			Argv: llz("env", "set", c.Env, "components.argoWorkflows.enabled=true", "components.clusterHealthWorkflow.enabled=true")},
		{Name: "env: obj-proxy", Src: "e2e-instantiate.yml:256-395", Phase: p,
			Argv: llz("env", "set", c.Env, "components.objProxy.enabled=true")},
		{Name: "render the spec", Src: "(the GitHub e2e renders before copying; apply-vpc then runs render --check)", Phase: p,
			Argv: llz("render")},
	}
	if c.Lane == LanePlatform {
		s = append(s,
			Step{Name: "seed the escape-hatch custom manifest", Src: "e2e-instantiate.yml:511-532", Phase: p, Func: seedEscapeHatch},
			Step{Name: "first-party charts are published", Src: "e2e-instantiate.yml:648-656 (check only: publishing is a GitHub workflow)", Phase: p,
				Argv: llz("ci", "chart-publish-check", "--root", ".")},
		)
	}
	s = append(s,
		Step{Name: "git init", Src: "e2e-instantiate.yml:534-576", Phase: p, Argv: []string{"git", "init", "-q", "-b", "main"}},
		Step{Name: "git add", Src: "e2e-instantiate.yml:534-576", Phase: p, Argv: []string{"git", "add", "-A"}},
		// --no-verify: copier's _tasks arm llz's pre-commit hook in the new repo,
		// and the CI instance is a fresh `git init` that never had it.
		Step{Name: "git commit", Src: "e2e-instantiate.yml:534-576", Phase: p,
			Argv: []string{"git", "commit", "-q", "--no-verify", "-m", "e2e-local: instantiate " + c.SHA}},
	)
	if c.Lane == LanePlatform {
		s = append(s,
			Step{Name: "force-push the instance to " + c.InstanceRepo, Src: "e2e-instantiate.yml:534-576", Phase: p,
				Argv: []string{"git", "push", "-f", "https://github.com/" + c.InstanceRepo + ".git", "HEAD:refs/heads/main"},
				Env:  pushAuthEnv("E2E_DISPATCH_TOKEN")},
			Step{Name: "delete the stale apl-" + c.Env + " branch", Src: "e2e-instantiate.yml:555-566", Phase: p, ContinueOnError: true,
				Argv: []string{"git", "push", "https://github.com/" + c.InstanceRepo + ".git", "--delete", "apl-" + c.Env},
				Env:  pushAuthEnv("E2E_DISPATCH_TOKEN")},
		)
	}
	return s
}

// pushAuthEnv authenticates git to github.com with tokenVar through git's
// environment config, so the token never appears in an argv the run prints.
// The value is expanded from the run environment when the step starts.
func pushAuthEnv(tokenVar string) map[string]string {
	return map[string]string{
		"GIT_CONFIG_COUNT":   "1",
		"GIT_CONFIG_KEY_0":   "http.https://github.com/.extraheader",
		"GIT_CONFIG_VALUE_0": "AUTHORIZATION: basic ${" + tokenVar + "_BASIC}",
	}
}

func provision(c Config) []Step {
	p := PhaseProvision
	e := c.Env
	s := []Step{
		{Name: "committed apl-values match the spec + pin", Src: "llz-terraform.yml:apply-vpc 452-453", Phase: p, Argv: llz("render", "--check")},
		{Name: "credential validity + scope", Src: "llz-terraform.yml:apply-vpc 500-513", Phase: p, Argv: llz("ci", "validate-tokens")},
		{Name: "apl-core chart version is supported", Src: "llz-terraform.yml:apply-vpc 523-524", Phase: p, Argv: llz("ci", "assert-apl-version", "--env", e)},
		{Name: "the account can build this k8sVersion", Src: "llz-terraform.yml:apply-vpc 547-548", Phase: p, Argv: llz("ci", "assert-k8s-version", "--env", e)},
		{Name: "resolve shared VPC", Src: "llz-terraform.yml:apply-vpc 552-562", Phase: p, Argv: llz("env", "vpc", e), CaptureStdout: "NET"},
	}
	hasNet := envSet("NET")
	for _, st := range tfInit(c, p, "vpc", "vpc/${NET}/terraform.tfstate") {
		st.When = hasNet
		s = append(s, st)
	}
	s = append(s,
		Step{Name: "tofu plan (shared VPC)", Src: "llz-terraform.yml:apply-vpc 584-587", Phase: p, Dir: dirVPC, When: hasNet,
			Argv: []string{"tofu", "plan", "-input=false", "-var-file=${NET}.tfvars", "-out=tfplan.bin"}},
		withWhen(planSafe(p, dirVPC, "", false), hasNet),
		Step{Name: "tofu apply (shared VPC)", Src: "llz-terraform.yml:apply-vpc 603-606", Phase: p, Dir: dirVPC, When: hasNet, Mutates: true,
			Argv: []string{"tofu", "apply", "-input=false", "-auto-approve", "tfplan.bin"}},

		Step{Name: "render tfvars (cluster)", Src: "llz-terraform.yml:apply-cluster 651-652", Phase: p, Argv: llz("render", e, "--tfvars-only", "--if-spec")},
		Step{Name: "account capacity / orphan pre-flight", Src: "llz-terraform.yml:apply-cluster 689-697", Phase: p,
			Argv: llz("ci", "preflight", "--deployment", e, "--fail-on-orphans", "true", "--orphan-threshold", "${ORPHAN_THRESHOLD}"),
			Env:  map[string]string{"PREFLIGHT_VPC_LIMIT": "0", "PREFLIGHT_VCPU_LIMIT": "0"}},
	)
	s = append(s, tfInit(c, p, "cluster", "")...)
	s = append(s,
		Step{Name: "import VPC/subnet if not in state", Src: "llz-terraform.yml:apply-cluster 713-715", Phase: p, Dir: dirCluster, Mutates: true,
			Argv: llz("ci", "tf-import", "--region", e)},
		Step{Name: "tofu plan (cluster)", Src: "llz-terraform.yml:apply-cluster 716-720", Phase: p, Dir: dirCluster,
			Argv: llz("ci", "tf-plan", "--out", "plan.txt", "--title", "Cluster plan", "--", "-var-file="+e+".tfvars", "-out=tfplan.bin")},
		planSafe(p, dirCluster, "linode_lke_node_pool,time_sleep", false),
		Step{Name: "phase mark", Src: "llz-terraform.yml:apply-cluster 765-774", Phase: p, Dir: dirCluster, Argv: llz("ci", "phase-mark", "tf-apply-cluster")},
		Step{Name: "tofu apply (cluster)", Src: "llz-terraform.yml:apply-cluster 765-774", Phase: p, Dir: dirCluster, Mutates: true,
			Argv: llz("ci", "tf-apply", "--plan", "tfplan.bin", "--var-file", e+".tfvars")},
		Step{Name: "phase mark", Src: "llz-terraform.yml:apply-cluster 765-774", Phase: p, Dir: dirCluster, Argv: llz("ci", "phase-mark", "tf-apply-done")},
		Step{Name: "cluster API endpoints", Src: "llz-terraform.yml:apply-cluster 776-781", Phase: p, Dir: dirCluster, Argv: llz("ci", "tf-output", "api_endpoints", "--json")},
		Step{Name: "export cluster_id", Src: "llz-terraform.yml:apply-cluster 787-791", Phase: p, Dir: dirCluster,
			Argv: llz("ci", "tf-output", "cluster_id", "--out-key", "cluster_id"), Outputs: map[string]string{"cluster_id": "CLUSTER_ID"}},
	)
	s = append(s, tfInit(c, p, "object-storage", "")...)
	s = append(s,
		Step{Name: "tofu plan (object storage)", Src: "llz-terraform.yml:apply-object-storage 1219-1223", Phase: p, Dir: dirObj,
			Argv: llz("ci", "tf-plan", "--out", "plan.txt", "--title", "Object Storage plan ("+e+")", "--lines", "40", "--", "-var-file="+e+".tfvars", "-out=tfplan.bin")},
		planSafe(p, dirObj, "", false),
		Step{Name: "tofu apply (object storage)", Src: "llz-terraform.yml:apply-object-storage 1264-1267", Phase: p, Dir: dirObj, Mutates: true,
			Argv: []string{"tofu", "apply", "-input=false", "-auto-approve", "tfplan.bin"}},
	)
	s = append(s, tfInit(c, p, "databases", "")...)
	s = append(s,
		Step{Name: "tofu plan (databases)", Src: "llz-terraform.yml:apply-databases", Phase: p, Dir: dirDB,
			Argv: llz("ci", "tf-plan", "--out", "plan.txt", "--title", "Databases plan ("+e+")", "--lines", "40", "--", "-var-file="+e+".tfvars", "-out=tfplan.bin")},
		planSafe(p, dirDB, "", false),
		Step{Name: "tofu apply (databases)", Src: "llz-terraform.yml:apply-databases", Phase: p, Dir: dirDB, Mutates: true,
			Argv: []string{"tofu", "apply", "-input=false", "-auto-approve", "tfplan.bin"}},
		Step{Name: "database summary", Src: "llz-terraform.yml:apply-databases", Phase: p, Dir: dirDB, Argv: llz("ci", "db-summary", "--region", e, "--phase", "apply")},
	)
	return s
}

func withWhen(s Step, w func(RunView) bool) Step { s.When = w; return s }

// runnerACL replays the lke-runner-acl composite: put this machine's public IP
// on (or take it off) the LKE-E control-plane ACL.
func runnerACL(c Config, phase Phase, mode string, failOnMissing, lease bool) Step {
	args := llz("ci", "runner-acl", mode, "--region", c.Env, "--tfvars-dir", dirCluster,
		fmt.Sprintf("--fail-on-missing=%t", failOnMissing))
	if lease {
		args = append(args, "--runner-configmap")
	}
	return Step{Name: "control-plane ACL: " + mode + " for this machine", Src: "actions/lke-runner-acl:109-138", Phase: phase, Argv: args}
}

func bootstrap(c Config) []Step {
	p := PhaseBootstrap
	e := c.Env
	avail := envIs("BAO_AVAILABLE", "true")
	notStandby := func(r RunView) bool { return r.Get("HA_ROLE") != "standby" }
	bao := "llz-bootstrap-openbao.yml:bootstrap "
	s := []Step{
		{Name: "resolve HA role", Src: bao + "198-203", Phase: p, Argv: llz("env", "resolve", e),
			Outputs: map[string]string{"role": "HA_ROLE", "peer": "HA_PEER"}},
		{Name: "credential validity + scope", Src: bao + "209-222", Phase: p, Argv: llz("ci", "validate-tokens")},
		{Name: "require APL_VALUES_REPO_TOKEN", Src: bao + "224-240", Phase: p, Argv: llz("ci", "require-secret", "APL_VALUES_REPO_TOKEN")},
		{Name: "require OPENBAO_SECRETS_WRITE_TOKEN", Src: bao + "224-240", Phase: p, Argv: llz("ci", "require-secret", "OPENBAO_SECRETS_WRITE_TOKEN")},
		{Name: "render tfvars", Src: bao + "247-249", Phase: p, Argv: llz("render", e, "--tfvars-only")},
		{Name: "object storage reachable", Src: bao + "256-259", Phase: p, Argv: llz("ci", "verify-object-storage", "--region", e)},
		// cluster-access: kubeconfig from state, then this machine onto the ACL
		// with a lease so the in-cluster firewall controller leaves it there.
		{Name: "fetch kubeconfig from state", Src: "actions/fetch-kubeconfig:68-94", Phase: p, Dir: dirCluster,
			Argv:    llz("ci", "fetch-kubeconfig-state", "--region", e, "--output", "${KUBECONFIG}"),
			Outputs: map[string]string{"available": "KUBECONFIG_AVAILABLE"}},
		withWhen(runnerACL(c, p, "open", true, true), envIs("KUBECONFIG_AVAILABLE", "true")),
		{Name: "phase mark", Src: bao + "296-303", Phase: p, Argv: llz("ci", "phase-mark", "wait-cluster-ready")},
		{Name: "wait for the API server (a new ACL entry can take ~20 min)", Src: bao + "296-303", Phase: p,
			Argv: llz("ci", "wait-cluster-ready", "--timeout", "1500", "--interval", "10")},
		{Name: "phase mark", Src: bao + "307-330", Phase: p, Argv: llz("ci", "phase-mark", "apl-core-install")},
		{Name: "install apl-core + Argo CD bootstrap", Src: bao + "307-330", Phase: p, Mutates: true,
			Argv: llz("ci", "bootstrap-cluster", "--env", e, "--cluster-id", "${CLUSTER_ID}",
				"--apps-repo-revision", "main", "--instance-repo", c.InstanceRepo),
			Env: map[string]string{"LKE_CLUSTER_ID": "${CLUSTER_ID}", "APPS_REPO_REVISION": "main", "GHCR_TOKEN": "${GHCR_READ_TOKEN}",
				"LINODE_DNS_TOKEN": "${LINODE_DNS_TOKEN_FOR_BOOTSTRAP}"}},
		{Name: "phase mark", Src: bao + "307-330", Phase: p, Argv: llz("ci", "phase-mark", "foundation-ready")},
		{Name: "API server still answers", Src: bao + "334-341", Phase: p,
			Argv: llz("ci", "wait-cluster-ready", "--timeout", "300", "--interval", "10", "--tfvars", dirCluster+"/"+e+".tfvars")},
		{Name: "seed the OpenBao seal key", Src: bao + "356-359", Phase: p, Argv: llz("ci", "bao-seed-seal-key", "--region", e)},
		{Name: "llz-openbao Argo app is synced", Src: bao + "370-371", Phase: p, Argv: llz("ci", "assert-argo-app", "--app", "llz-openbao", "--within", "240")},
		{Name: "pin the keycloak gateway alias", Src: bao + "385-386", Phase: p, Argv: llz("ci", "pin-keycloak-gateway-alias", "--region", e)},
		{Name: "OpenBao pods up", Src: bao + "388-391", Phase: p,
			Argv: llz("ci", "wait-pods", "--namespace", "llz-openbao", "--timeout", "600", "platform-openbao-0", "platform-openbao-1", "platform-openbao-2")},
		{Name: "init/unseal OpenBao", Src: bao + "406-414", Phase: p, Argv: llz("ci", "bao-ensure-ready", "--region", e),
			Outputs: map[string]string{"available": "BAO_AVAILABLE"}},
		{Name: "require OPENBAO_SECRETS_WRITE_TOKEN", Src: bao + "432-438", Phase: p, When: avail, Argv: llz("ci", "require-secret", "OPENBAO_SECRETS_WRITE_TOKEN")},
		{Name: "resolve Harbor URL", Src: bao + "444-446", Phase: p, When: avail, Argv: llz("ci", "resolve-harbor-url", "--region", e)},
		{Name: "configure OpenBao", Src: bao + "450-452", Phase: p, When: avail, Argv: llz("ci", "bao-configure", "--region", e)},
		{Name: "configure Keycloak", Src: bao + "462-465", Phase: p, When: avail, ContinueOnError: true, Argv: llz("ci", "keycloak-configure", "--region", e)},
		{Name: "seed OpenBao", Src: bao + "473-481", Phase: p, When: avail, Argv: llz("ci", "bao-seed-all", "--region", e)},
		{Name: "mint bootstrap OBJ keys", Src: bao + "490-494", Phase: p, When: avail, Mutates: true, Argv: llz("ci", "mint-bootstrap-objkeys", "--region", e)},
		{Name: "databases declared?", Src: bao + "510-513", Phase: p, When: avail, Argv: llz("ci", "db-declared", "--region", e),
			Outputs: map[string]string{"declared": "DB_DECLARED"}},
	}
	dbOn := and(avail, envIs("DB_DECLARED", "true"))
	for _, st := range tfInit(c, p, "databases", "") {
		st.When = dbOn
		s = append(s, st)
	}
	s = append(s,
		Step{Name: "seed the database admin", Src: bao + "536-539", Phase: p, Dir: dirDB, When: dbOn, Argv: llz("ci", "seed-db-admin", "--region", e)},
		Step{Name: "rotate the database admin", Src: bao + "551-556", Phase: p, Dir: dirDB, When: dbOn, Argv: llz("ci", "rotate-db-admin", "--region", e, "--rotate-now", "--apply")},
		Step{Name: "mint the bootstrap PAT", Src: bao + "564-568", Phase: p, When: avail, Mutates: true, Argv: llz("ci", "mint-bootstrap-pat", "--region", e)},
		Step{Name: "seed the broad PAT", Src: bao + "576-580", Phase: p, When: avail, Argv: llz("ci", "seed-broad-pat", "--region", e)},
		Step{Name: "seed the SSE-C key", Src: bao + "596-598", Phase: p, When: avail, Argv: llz("ci", "seed-ssec-key", "--region", e)},
		Step{Name: "nudge Argo CD", Src: bao + "621-624", Phase: p, When: avail, ContinueOnError: true, Argv: llz("ci", "nudge-argo")},
		Step{Name: "is Harbor deployed?", Src: bao + "632-643", Phase: p, When: avail, OkVar: "HARBOR_PRESENT",
			Argv: []string{"kubectl", "-n", "harbor", "get", "svc", "harbor-core"}},
		Step{Name: "wait for Harbor", Src: bao + "632-643", Phase: p, When: and(avail, envIs("HARBOR_PRESENT", "true")), Argv: llz("ci", "wait-harbor")},
		Step{Name: "PVC storage classes", Src: bao + "666-668", Phase: p, When: and(avail, notStandby), Argv: llz("ci", "audit-pvc-storageclass")},
		Step{Name: "database assertions", Src: bao + "682-684", Phase: p, Argv: llz("ci", "assert-database")},
		Step{Name: "revoke the OpenBao root token", Src: bao + "691-700", Phase: p, Always: true, ContinueOnError: true,
			When: envSet("OPENBAO_ROOT_TOKEN"), Argv: llz("openbao", "exec", "--", "token", "revoke", "-self")},
		Step{Name: "kick the Harbor provisioner", Src: bao + "757-760", Phase: p, When: notStandby, ContinueOnError: true, Argv: llz("ci", "kick-harbor-provisioner")},
		Step{Name: "phase mark", Src: bao + "766-769", Phase: p, Argv: llz("ci", "phase-mark", "converge")},
		Step{Name: "converge", Src: bao + "766-769", Phase: p, Argv: llz("ci", "converge", "--budget", "1200")},
		Step{Name: "Harbor trusts the obj-proxy CA", Src: bao + "788-789", Phase: p, Argv: llz("ci", "harbor-trust-obj-proxy-ca")},
		// Before the suite: its broad-pat lane rotates the PAT this reads.
		Step{Name: "volume encryption", Src: bao + "817-821", Phase: p, Argv: llz("ci", "assert-volume-encryption")},
		Step{Name: "assert suite", Src: bao + "835-845", Phase: p, Argv: llz("ci", "assert-suite"),
			Env: map[string]string{"LLZ_ALLOW_APL_CHART_MAJOR_DRIFT": c.AllowAPLChartMajorDrift}},
		Step{Name: "diagnose Argo CD", Src: bao + "858-863", Phase: p, Always: true, ContinueOnError: true, When: failed, Argv: llz("ci", "diagnose-argocd")},
		Step{Name: "diagnose the reconciler", Src: bao + "872-875", Phase: p, Always: true, ContinueOnError: true, When: failed, Argv: llz("ci", "diagnose-reconciler")},
		Step{Name: "collect timing", Src: bao + "882-885", Phase: p, Always: true, ContinueOnError: true,
			Argv: llz("ci", "collect-timing", "--dir", "${RUNNER_TEMP}/timing", "--title", "bootstrap (cluster + openbao) timeline", "--image-pulls", "--apl-operator")},
		withAlways(runnerACL(c, p, "revoke", false, false)),
		Step{Name: "no bootstrap step reported errors", Src: bao + "913-918", Phase: p, Always: true, Func: noBootstrapErrors},
	)
	return s
}

func withAlways(s Step) Step { s.Always = true; return s }

// replan is the second dispatch: a fresh plan of the cluster root must propose
// nothing. It runs only on a clean provision.
func replan(c Config) []Step {
	p := PhaseReplan
	e := c.Env
	s := []Step{
		{Name: "render tfvars (cluster)", Src: "release-e2e-lane.yml:325-334 -> apply-cluster", Phase: p, Argv: llz("render", e, "--tfvars-only", "--if-spec")},
		{Name: "orphan pre-flight (report only)", Src: "llz-terraform.yml:apply-cluster 689-697", Phase: p,
			Argv: llz("ci", "preflight", "--deployment", e, "--fail-on-orphans", "false", "--orphan-threshold", "${ORPHAN_THRESHOLD}"),
			Env:  map[string]string{"PREFLIGHT_VPC_LIMIT": "0", "PREFLIGHT_VCPU_LIMIT": "0"}},
	}
	s = append(s, tfInit(c, p, "cluster", "")...)
	s = append(s,
		Step{Name: "import VPC/subnet if not in state", Src: "llz-terraform.yml:apply-cluster 713-715", Phase: p, Dir: dirCluster,
			Argv: llz("ci", "tf-import", "--region", e)},
		Step{Name: "tofu plan (cluster)", Src: "llz-terraform.yml:apply-cluster 716-720", Phase: p, Dir: dirCluster,
			Argv: llz("ci", "tf-plan", "--out", "plan.txt", "--title", "Cluster plan", "--", "-var-file="+e+".tfvars", "-out=tfplan.bin")},
		Step{Name: "the plan proposes nothing", Src: "llz-terraform.yml:apply-cluster 733-737", Phase: p, Dir: dirCluster,
			Argv: []string{"tofu", "show", "-json", "tfplan.bin"}, PipeTo: llz("ci", "assert-upgrade-plan", "--expect-no-changes")},
	)
	s = append(s, tfInit(c, p, "object-storage", "")...)
	s = append(s,
		Step{Name: "tofu plan (object storage)", Src: "llz-terraform.yml:apply-object-storage 1219-1223", Phase: p, Dir: dirObj,
			Argv: llz("ci", "tf-plan", "--out", "plan.txt", "--title", "Object Storage plan ("+e+")", "--lines", "40", "--", "-var-file="+e+".tfvars", "-out=tfplan.bin")},
		planSafe(p, dirObj, "", true),
	)
	return s
}

// Teardown is the destroy, in the order destroy-cluster runs it: the cluster,
// then the leftovers it can strand (Volumes, NodeBalancers), the VPC last, the
// minted keys, and finally the orphan gate. Every step is Always — once the
// cluster is gone a later sweep failing must not stop the next one.
//
// It is exported so `--teardown-only` can run it alone against a previous run
// that was kept or that died before its own teardown.
func Teardown(c Config) []Step {
	c = c.withDefaults()
	p := PhaseTeardown
	e := c.Env
	confirm := "destroy:" + e + ":cluster"
	s := []Step{
		{Name: "confirm the destroy", Src: "llz-terraform.yml:pre-destroy-cluster", Phase: p, Argv: llz("ci", "assert-destroy-confirm", e, "cluster", confirm)},
		{Name: "render tfvars", Src: "llz-terraform.yml:pre-destroy-cluster", Phase: p, Argv: llz("render", e, "--tfvars-only")},
		runnerACL(c, p, "open", false, false),
		{Name: "unwedge finalizers that would hang the destroy", Src: "llz-terraform.yml:pre-destroy-cluster", Phase: p, Dir: dirCluster, ContinueOnError: true,
			Argv: llz("ci", "destroy-unwedge", "--region", e)},
	}
	if c.Lane == LanePlatform {
		s = append(s, Step{Name: "clear this cluster's OpenBao/Harbor env secrets", Src: "llz-terraform.yml:pre-destroy-cluster", Phase: p,
			Argv: llz("ci", "clear-cluster-secrets", "--env", "infra-"+e)})
	}
	s = append(s, runnerACL(c, p, "revoke", false, false))
	s = append(s, tfInit(c, p, "cluster", "")...)
	s = append(s,
		Step{Name: "import anything not in state", Src: "llz-terraform.yml:destroy-cluster", Phase: p, Dir: dirCluster, Argv: llz("ci", "tf-import", "--region", e, "--nonfatal")},
		Step{Name: "capture the cluster id + its PVC volumes", Src: "llz-terraform.yml:destroy-cluster", Phase: p, Dir: dirCluster, Argv: llz("ci", "teardown-capture", "--region", e)},
		Step{Name: "tofu destroy (cluster)", Src: "llz-terraform.yml:destroy-cluster", Phase: p, Dir: dirCluster, Argv: llz("ci", "tf-destroy", "--var-file="+e+".tfvars")},
		Step{Name: "empty the data buckets", Src: "llz-terraform.yml:destroy-cluster (drain_data_buckets=true)", Phase: p, Argv: llz("--yes", "ci", "drain-obj-buckets", "--region", e)},
		Step{Name: "force-delete leftovers", Src: "llz-terraform.yml:destroy-cluster", Phase: p, Argv: llz("--yes", "ci", "teardown-force-delete", "--region", e)},
		Step{Name: "sweep this cluster's PVC volumes", Src: "llz-terraform.yml:destroy-cluster", Phase: p, When: envSet("CLUSTER_PVC_VOLUME_IDS"),
			Argv: llz("--yes", "ci", "reap-volumes", "--env", e, "--volume-ids", "${CLUSTER_PVC_VOLUME_IDS}", "--wait-detach", "600", "--require-empty", "--attempts", "4", "--retry-delay", "30")},
		Step{Name: "sweep this cluster's NodeBalancers", Src: "llz-terraform.yml:destroy-cluster", Phase: p, When: envSet("LKE_CLUSTER_ID"),
			Argv: llz("--yes", "ci", "reap-nodebalancers", "--cluster-id", "${LKE_CLUSTER_ID}", "--require-empty", "--attempts", "4", "--retry-delay", "30")},
		Step{Name: "delete the VPC", Src: "llz-terraform.yml:destroy-cluster", Phase: p, Argv: llz("--yes", "ci", "teardown-delete-vpc", "--region", e, "--require-deleted")},
		Step{Name: "reap minted OBJ keys", Src: "llz-terraform.yml:destroy-cluster", Phase: p, ContinueOnError: true, Argv: llz("--yes", "ci", "reap-objkeys", "--env", e)},
	)
	if c.DestroyData {
		s = append(s, destroyData(c)...)
	}
	s = append(s, Step{Name: "nothing leaked", Src: "llz-terraform.yml:destroy-cluster", Phase: p,
		Argv: llz("ci", "assert-no-orphans", "--deployment", e, "--threshold", "${ORPHAN_THRESHOLD}", "--attempts", "5", "--retry-delay", "30")})
	for i := range s {
		s[i].Always = true
	}
	return s
}

// destroyData destroys the two roots the GitHub e2e keeps. The buckets were
// already emptied above; a bucket that still holds objects fails its destroy,
// and the run reports it rather than deleting more aggressively.
func destroyData(c Config) []Step {
	p := PhaseTeardown
	e := c.Env
	var s []Step
	for _, m := range []string{"databases", "object-storage"} {
		s = append(s, Step{Name: "confirm the destroy (" + m + ")", Src: "llz-terraform.yml:destroy-" + m, Phase: p,
			Argv: llz("ci", "assert-destroy-confirm", e, m, "destroy:"+e+":"+m)})
		s = append(s, tfInit(c, p, m, "")...)
		s = append(s, Step{Name: "tofu destroy (" + m + ")", Src: "llz-terraform.yml:destroy-" + m, Phase: p, Dir: "terraform-iac-bootstrap/" + m,
			Argv: llz("ci", "tf-destroy", "--var-file="+e+".tfvars")})
	}
	return s
}

// Omitted lists what the GitHub e2e does that this replay does not, and why.
// `--dry-run` prints it, so the gap is visible every time the plan is.
func Omitted(l Lane) []string {
	o := []string{
		"llz-functional + assert-adopter-pin (release-e2e-lane.yml): already covered by `make ci-local` (instance-test / llz-functional).",
		"tf-lint / checkov on the instance (assert-instance-pr-gates): a draft PR whose checks run on GitHub; `make ci-local` runs the same linters on the template.",
		"ci image pins (pin-instance-images, assert-image-fresh): they pick the runner's container image; here tofu/kubectl/llz come from your PATH.",
		"timing/artifact uploads and step summaries: summaries are collected into the run directory instead.",
	}
	if l == LanePlatform {
		o = append(o,
			"Kyverno CronJob dry-run preflight (llz-bootstrap-openbao.yml:715-749): warn-only inline shell in CI.",
			"standby-only steps (peer CA, standby Harbor robots): the e2e deployment is standalone.",
			"chart and image PUBLISHING: those are GitHub workflows on the public template repo; this run checks they exist and tells you how to publish them if not.",
		)
	}
	return o
}

// argvString renders a command for the log.
func argvString(argv []string) string {
	q := make([]string, len(argv))
	for i, a := range argv {
		if a == "" || strings.ContainsAny(a, " \t'\"$") {
			q[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		} else {
			q[i] = a
		}
	}
	return strings.Join(q, " ")
}
