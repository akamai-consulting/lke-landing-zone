# apl-core migration runbook

This runbook covers the operational procedure for cutting a cluster over to
**Akamai App Platform (apl-core)**. It assumes you have already read the
architecture rationale in the [adopter guide](adopter-guide.md) and have access
to all the credentials listed in the [bootstrap-openbao runbook](runbooks/bootstrap-openbao.md)
and the [Linode account request checklist](infosec/linode-account-request-checklist.md).

The cutover happens **per cluster**, not all at once. The promotion path is
**lab → staging → primary → secondary** (rename to match your own `<env>` set).

## Phase 0 — Prerequisites (one-time)

- [ ] DNS zone for the per-env hostnames already exists in Linode DNS
      (`<cluster_domain>` from the per-env tfvars). Apl-core ExternalDNS
      creates A records under that zone; the zone itself must pre-exist.
- [ ] `LINODE_DNS_TOKEN` GitHub secret seeded — apl-core's ExternalDNS
      and cert-manager DNS-01 solver both use it. Without it ACME
      challenges fail and TLS never issues.
- [ ] **DNS-01 webhook — no action needed (apl-core owns it).** apl-core
      deploys `cert-manager-webhook-linode` as part of its cert-manager
      integration, registering the `acme.slicen.me` API group (the slicen chart
      default) and holding the Linode token from `LINODE_DNS_TOKEN` above. The
      landing zone no longer ships its own webhook Application, nor a
      `manifest/dns/` base; the `llz-letsencrypt-{production,staging}`
      ClusterIssuers come from the managed App Platform and
      target that group via `groupName: acme.slicen.me` + `solverName: linode`.
      Just confirm apl-core's `cert-manager-webhook-linode` pod reaches Ready
      (its APIService `v1alpha1.acme.slicen.me` shows `Available=True`) — if it
      doesn't, every Let's Encrypt Certificate sits in Pending and no Istio
      Gateway gets TLS.
- [ ] **Leave the apl chart version alone.** This used to say "update
      `spec.cluster.bootstrap.aplChartVersion` in each `environments/<env>.yaml`
      to match", and that instruction is now the wrong move twice over. An omitted
      pin resolves to `clusterspec.BaselineAplChartVersion`
      (`tools/internal/shared/clusterspec/aplversion.go`), and `llz upgrade`
      REMOVES a pin naming a version llz itself set — so writing one back only
      re-creates the stale field the upgrade just retired. And on managed App
      Platform the pin reaches no cluster at all: Linode installs apl-core,
      `apl_enabled` is create-time only, and the Linode API has no version field,
      so the pin moves nothing but what `llz ci assert-apl-version` resolves.
      Set it only to hold that assertion at a version of your own choosing. llz
      then leaves it alone — with one honest exception: a hold at a version that
      *happens* to be one llz itself once targeted (`v6.2.0`, say) is
      indistinguishable in the file from a pin that was tracking the baseline and
      got left behind, so the upgrade drops it and you re-add it. A hold on
      anything else — including a release candidate — survives untouched.
      To see what is actually RUNNING — the only version that matters on managed —
      use `llz ci assert-apl-deployed-version`, which reads the image tag of the
      `apl-operator` container — apl-core renders it from `otomi.version`, the
      platform version. (Not the Deployment's chart labels — up to 6.3 apl-core
      relabelled them so a healthy cluster read as `0.2.0`, and from 6.4 it writes
      no version label at all.) To see what is
      published, `helm repo add apl https://linode.github.io/apl-core && helm repo update && helm search repo apl/apl --versions | head`.
      Note the `v`: apl-core's published chart version gained the prefix at 6.1.0, and a
      bare `6.x.y` still resolves but only via helm's "unable to find exact
      version requested" fallback. The supported FLOOR is `6.0.0`, so an instance
      mid-rollout warns rather than fails. If you are upgrading
      an existing 5.x cluster (rather than cutting over a fresh one), read the
      [apl-core v6 migration design](designs/apl-core-v6-migration.md) first — it
      covers the breaking changes (ESO becomes a core app, Gitea→git-server,
      ingress-nginx→Gateway API) and the in-place upgrade path. For 6.0.0 → 6.1.0
      read [the 6.1.0 upgrade note](designs/apl-core-v61-upgrade.md) — in
      particular the **apl-operator annotation that must be applied before the
      upgrade rolls**. For 6.3 → 6.5 read [the 6.5 upgrade note](designs/apl-core-v65-upgrade.md):
      no pre-upgrade action, but apl-core 6.5 default-denies Loki and removes
      the in-cluster git-server once BYO-Git is configured — its lab checklist
      says what to verify.
- [ ] **Mirror `apl-values/` to an HTTPS-reachable Git host** (the placeholder
      is `https://github.com/<org>/apl-values.git`). apl-core's values
      schema enforces `^https?://.+` on the values-repo URL; SSH is not
      supported. A `github.com` that requires per-cluster node-IP allowlisting
      cannot satisfy LKE-E, so the values tree cannot live there for apl-core
      to read.
      Recommended: a github.com private repo synced from your primary Git host
      via a CI job, or an internal HTTPS mirror.
- [ ] Update the values-repo URL + username in the spec
      (`spec.cluster.bootstrap`) in every `environments/<env>.yaml` if the
      placeholder values don't match your environment.
- [ ] Note that OpenBao's KV-v2 mount, Kubernetes auth, and policies are
      configured by `llz ci bao-configure` (run from `bootstrap-openbao.yml`
      after the cluster is up), not by a Terraform root.

## Phase 1 — Lab cutover (the rehearsal)

The lab cluster is disposable. Use it to shake out anything that's still
hand-rolled or that doesn't fit apl-core's defaults before touching staging.

1. **Bump node count to 3** — apl-core's minimum is 3 × 8GB/4vCPU. Edit it in the
   SPEC (`environments/<env>.yaml`), not in the tfvars: everything under
   `terraform-iac-bootstrap/` is a gitignored build artifact that `llz render`
   rewrites from the spec before every Terraform op, so an edit there survives
   only until the next run.

2. **Apply cluster + object-storage Terraform**, from your instance root:
   ```bash
   llz render <env>
   cd terraform-iac-bootstrap/cluster
   llz tofu --region <env> -- apply -var-file=<env>.tfvars
   cd ../object-storage
   llz tofu --region <env> -- apply -var-file=<env>.tfvars
   ```
   `llz tofu` rather than a bare `tofu`: the roots encrypt state at rest, so an
   init that configures the backend needs `$TF_ENCRYPTION`, and llz resolves that
   environment for you.
   (Historical: earlier releases copied `LOKI_S3_*` outputs into the
   `infra-<env>` GitHub environment secrets.

3. **Run the in-cluster bootstrap** — this is the apl-core install:
   ```bash
   llz ci bootstrap-cluster --env <env>
   ```
   It Helm-installs apl-core and blocks until the `apl-operator` deployment is
   Ready. There is no `cluster-bootstrap` Terraform root — Terraform owns day-0
   infrastructure only (ADR 0002).

4. **Watch the helmfile pipeline** in apl-operator logs:
   ```bash
   kubectl logs -n apl-operator -l app.kubernetes.io/name=apl-operator -f
   ```
   Expect 10-15 minutes of helmfile activity. apl-core installs ~40 components
   in dependency order: namespaces → Kyverno → Sealed Secrets → ESO → cert-manager
   → CNPG → kube-prometheus-stack/Grafana/Loki → Istio → Keycloak/Gitea/Harbor/Argo CD
   → apl-api/apl-console (apl-core's bundled Tekton chart is disabled in the
   per-env values.yaml — cert-automation runs on Argo Workflows + Events).

5. **Get the Console URL and admin credentials**:
   ```bash
   kubectl get configmap welcome -n apl-operator -o jsonpath='{.data.consoleUrl}'
   # apl-core names the credentials Secret in the same ConfigMap — read it from
   # there rather than hard-coding it (it is platform-admin-initial-credentials in
   # apl-secrets on 6.5; an older runbook named a Secret that never existed on managed).
   S=$(kubectl get configmap welcome -n apl-operator -o jsonpath='{.data.secretName}')
   N=$(kubectl get configmap welcome -n apl-operator -o jsonpath='{.data.secretNamespace}')
   kubectl get secret "$S" -n "$N" -o jsonpath='{.data.username}' | base64 -d ; echo
   kubectl get secret "$S" -n "$N" -o jsonpath='{.data.password}' | base64 -d ; echo
   ```
   This is the `otomi`-realm **Console** login (`platform-admin@<domain>`). It is
   NOT the Keycloak master-realm admin LLZ itself uses (`keycloak/keycloak-initial-admin`,
   user `otomi-admin`) — see `tools/internal/shared/keycloak/client.go`.

6. **Verify the `manifest/` tree reconciles.** Apl-core's in-cluster
   Argo CD picks up the values repo (configured via `otomi.git.path: apl-values/<env>`)
   and applies the manifests recursively. The lab cluster will sync from the
   shared manifest base (via the per-env `manifest/kustomization.yaml`)
   plus the per-env `manifest/ingress/` overlay.
   ```bash
   kubectl -n argocd get applications
   ```
   Expect to see the AppProjects (e.g. `<project>-support`) plus Applications
   for OpenBao, cert-manager-webhook-linode, cert-manager extras, the
   internal-CIDR firewall controller (suspended), and any others you ship.

   > **The first 10-15 minutes will be noisy.** Several Applications ship
   > resources whose CRDs are installed by apl-core itself
   > (ServiceMonitor + PrometheusRule via kube-prometheus-stack;
   > Gateway, VirtualService, Certificate via Istio + cert-manager;
   > ExternalSecret + ClusterSecretStore via ESO; Workflow, WorkflowTemplate,
   > EventBus, EventSource, Sensor via the Argo Workflows + Argo Events
   > Applications shipped from this template). Until apl-core's helmfile
   > finishes those installs, Argo CD reports `no matches for kind …` for
   > each affected Application. This is **expected and self-healing** —
   > Argo CD retries with exponential backoff. Wait for the apl-operator
   > log line `helmfile-91.artifacts.yaml.gotmpl: completed` (the last
   > helmfile stage) before treating any Application Degradation as real.

7. **Bootstrap OpenBao**:
   ```bash
   gh workflow run bootstrap-openbao.yml -f region=<env>
   ```

   `region` is the *deployment* name, not a Linode region, and the workflow
   detects cluster state itself — there is no `mode` to select. On a FIRST init,
   pass `-f openbao_escrow_pubkey_b64=<base64 of your RSA public-key PEM>` as
   well: it is the only way to obtain an offline copy of the recovery shares, and
   they are minted exactly once.

   Then copy the static seal key (`OPENBAO_SEAL_KEY`, read from the cluster — it
   is never printed) to offline storage, and decrypt the escrowed shares with
   your offline private key. **Keep at least 3 of the 5**: the threshold is 3, so
   a copy of fewer authorizes nothing. See
   [docs/runbooks/bootstrap-openbao.md](runbooks/bootstrap-openbao.md).

8. **Verify ESO ClusterSecretStore + downstream ExternalSecrets** are syncing:
   ```bash
   kubectl -n external-secrets get clustersecretstore openbao
   kubectl get externalsecret -A
   ```

9. **Verify Istio Gateway routes**:
   ```bash
   kubectl -n istio-system get gateway,virtualservice
   kubectl -n harbor get gateway,virtualservice
   curl -kI https://otel.<env>.<cluster_domain>/v1/metrics    # expect 401 (no auth) or 200 (with token)
   curl -kI https://harbor.<env>.<cluster_domain>/v2/         # expect 401
   ```

10. **Trigger a cert-automation rehearsal** (if your product ships a
    certificate-rebuild Workflow):
    ```bash
    # Force a Secret resourceVersion bump
    kubectl -n cert-manager annotate secret <tls-secret> force-rebuild=$(date +%s) --overwrite
    # The EventSource watch should fire ~immediately; a rebuild Workflow
    # lands in cert-automation within seconds.
    kubectl -n cert-automation get workflow
    ```

If anything in steps 6-10 is unhealthy, iterate on `apl-values/<env>/` and
re-apply. The Argo CD reconciler does the rest.

## Phase 2 — Staging

Repeat all of Phase 1 against the staging cluster using `staging.tfvars`.
Sign off the staging runbook before moving to production.

## Phase 3 — Production cutover

If your topology tolerates a single region being down (e.g. a dual-region
setup that absorbs traffic from the other side), take advantage of this to cut
over one production region at a time.

1. **Primary**: repeat Phase 1 steps 2-10 with `primary.tfvars`.
2. **Secondary**: repeat with `secondary.tfvars`. If a region carries an
   additional Istio Gateway for OpenBao, it lives under that env's
   `manifest/ingress/openbao-gateway.yaml`.
3. **Update the secondary OpenBao address placeholder** in the primary env's
   `values.yaml` with the secondary OpenBao Gateway hostname, then re-sync.
4. **Run cross-region consistency check** — read a known key from each region and
   compare (a divergence means a dual-write didn't land):
   ```bash
   diff <(llz openbao get active   secret/<project>/keys <app_secret>) \
        <(llz openbao get standby secret/<project>/keys <app_secret>) && echo "in sync"
   ```

## Phase 4 — Retire dead code

Once all clusters are green for at least one full cycle (cert renewal,
cert-automation Workflow firing), delete
any legacy paths left over from a pre-apl-core deployment.

## Rollback

If apl-core itself is the problem (not your manifests), the rollback path is
**recreate the LKE-E cluster** — apl-core has no clean uninstall path because
it manages 40+ namespaces with finalizers. Restore by:

1. `terraform destroy` in `cluster/` to remove the LKE-E cluster.
2. Roll the working tree back to before the migration change.
3. Re-apply `cluster/`, then re-run `llz ci bootstrap-cluster` to rebuild the
   bootstrap Argo CD install.

Production cutover gate: **lab + staging green for at least one full chaos
cycle** (delete a node, kill the OpenBao leader, force a cert-rebuild
Workflow) before touching primary.

## Carried-forward known issues

| Issue | Status |
|---|---|
| cert-manager-webhook-linode chart URL placeholder | Resolve before lab apply succeeds with Let's Encrypt prod issuer |
| Secondary OpenBao address | Updated after Phase 3 step 2 |
| mTLS CA in K8s Secret rather than OpenBao PKI engine | Per your org's policy — PKI backlog |
| OTLP log pipeline disabled | Tracked |
| apl-core apiserver NetworkPolicies vs LKE-E post-DNAT port 6443 | Audit during Phase 1; patch via `manifest/` if needed |
| PSS `restricted` vs Istio sidecar injection | Verify during Phase 1; switch to `baseline` or selective injection if it breaks |
| Keycloak federation deferred | Non-blocking |
