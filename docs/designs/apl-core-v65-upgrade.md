# Design: apl-core 6.3.0 → 6.5.1 upgrade

**Status:** Partial — baseline moved on branch `chore/apl-core-v651`; pinned to the
GA `v6.5.1` release (published 2026-12-01; `v6.6.0` was still a release candidate).
Validate in lab before any non-lab promotion.
**Relates to:** [apl-core-v61-upgrade.md](apl-core-v61-upgrade.md) (the audit format
this follows), [apl-core-migration-runbook.md](../apl-core-migration-runbook.md),
`tools/internal/shared/clusterspec/aplversion.go`.

## Why

`v6.5.1` is the latest GA. The span covers two minors (6.4.x was never a baseline),
212 upstream commits, and two `values-schema.yaml` changes. **This bump is not
passive.** `manageAplVersion` defaults to true (#558), so on its next `llz render`
every owned deployment's operator crosses the 6.4.0 and 6.5.0 runtime upgrades.

As with 6.1, most of this document is the **negative** result: which contracts were
checked and found unchanged. Two of them were not, and both broke silently at
runtime.

## What the landing zone depends on, and what 6.4/6.5 did to it

Each row was checked against the `v6.3.0…v6.5.1` source, not the release notes.

| Contract LLZ depends on | Verified at v6.5.1 | Verdict |
|---|---|---|
| **apl-values env-tree paths and kinds**: `env/apps/<n>.yaml` (AplApp), `env/settings/obj.yaml` (AplObjectStorage), `env/settings/otomi.yaml` (AplCapabilitySet `spec.version`), `env/teams/<n>/{settings,apps}.yaml` | `src/common/repo.ts`: kinds and jsonPaths unchanged. The globs tightened to exact names, AplUser/AplKms maps dropped, `.dec` merge dropped, `loadFileToSpec` now `set`s | **unchanged** for LLZ, which writes exactly those names and no `.dec`/users/kms files |
| **values schema** (`9502538c` → `a0953e77` @6.4.0 → `208d69aa` @6.5.0) | Removed: generated-secret fields, `apps.otomi-operator`, `kms`, `users`, gateway `targetMemoryUtilizationPercentage`. Added: `apps.dex`, `apps.keycloak.enabled`, `otomi.oidc.authenticationLayer`, per-app `networkPolicies` | **unchanged** for LLZ, which renders none of the removed keys. Every app LLZ toggles still exists |
| **BYO-Git Secret** `apl-secrets/apl-git-config` | `chart/apl/templates/02-git-secret.yaml` unchanged. Single-branch clone (#3789) and explicit-refspec fetch only ever read `apl-<env>` | **unchanged** |
| **apl-operator identity**: Deployment and container `apl-operator`, `app.kubernetes.io/name`, image tag from `otomi.version` | #3570 merged `chart/` and `charts/apl-operator` into one template (symlink); no version label any more | **code unchanged**, comments corrected (the `0.2.0` label claim) |
| **Published chart string** | `version: v6.5.1`, tag `apl-v6.5.1` in the published index | **unchanged** convention |
| **Keycloak as issuer**: `otomi/otomi-api` `SSO_ISSUER`, `keycloak/keycloak-initial-admin` (`otomi-admin`) | Keycloak still default-on, Dex opt-in (`apps.dex.enabled: false`, `authenticationLayer: keycloak`). Both objects still produced with the same keys | **unchanged** (see follow-up 1) |
| **ESO API versions** LLZ writes (`external-secrets.io/v1`, PushSecret `v1alpha1`) | ESO 2.9.0 → 2.14.0; both still served | **unchanged** |
| **Object-storage handoff** `apl-secrets/obj-secrets` → `loki-s3-linode-credentials` | `values/loki/loki-raw.gotmpl` still reads `provider_linode_secretAccessKey` via `core-secrets-store` | **unchanged** |
| **Loki tuning paths** LLZ overrides (`ingester.resources`, `ingester.persistence.claims`, `loki.ingester.wal.replay_memory_ceiling`) | All present in Loki chart 20.4.1 | **unchanged** |
| **Loki gateway reachable by OpenBao's promtail** | **#3632: Loki NetworkPolicies on by default.** The gateway admits only `otel/otel.platform-logs` | **BROKEN → fixed** (§1) |
| **In-cluster git-server as the re-seed source** | **#3718: git-server disabled when the values repo is external**, including on upgrade (values-change 75) | **BROKEN → fixed** (§2) |

## What DID change, and what we did about it

### 1. Loki default-denies every pusher but apl-core's own

`charts/apl-network-policies/templates/networkpolicies/loki.yaml` selects every Loki
pod. The OpenBao promtail sidecar's egress allow stopped being sufficient: its audit
pushes were dropped at the gateway.

`llz-cluster-foundation` 0.1.17 adds `loki-gateway-allow-llz-pushers`
(`networkPolicies.lokiGatewayIngress`). It **restates apl-core's own collector**
because on an apl-core < 6.5 it is the only policy selecting the gateway, and so the
one that makes it default-deny. It also admits the `assert-network-enforcement`
scratch namespace. Without that, the gate's "must be denied" dial to the gateway
would be refused by Loki's ingress policy and the gate would pass vacuously.
`TestDeniedTargetIsAdmittedAtItsOwnIngress` holds the two together.

### 2. git-server disappears after the BYO-Git repoint

The re-bootstrap repair rebuilt a missing `apl-<env>` branch from the abandoned tree
at `git-server.git-server.svc`. On any migrated cluster that rolls to 6.5 that
Service is gone. The bootstrap now probes for it and, on a definite NotFound, fails
the Job immediately with the cause instead of after its 13-minute budget. **Recovery
from a missing branch on 6.5 is from GitHub history**, e.g.
`git push origin <last-good-sha>:refs/heads/apl-<env>`.

### 3. Component bumps worth knowing about

| Component | 6.3.0 → 6.5.1 | Why it matters here |
|---|---|---|
| **Argo CD** | chart 9.7.1 → **10.11.7** (v3.4 → v3.5) | Chart 10 sets `global.networkPolicy.create: true`: repo-server and redis now admit only Argo CD components. LLZ talks to Argo only via CRs and the kube API, so no change, but keep it in mind for the repo-server↔redis `WRONGPASS` self-heal in `health.go`. |
| **Loki** | chart 18.11.3 → **20.4.1** (app 3.7.6 → 3.7.9) | The 19/20 breaking changes (MinIO removed, headless-service annotations) do not touch LLZ. See §1 for the network policies. |
| **kube-prometheus-stack / Grafana** | 88.6.1 → **92.22.0** / Grafana 12 → **14** | `monitoring.coreos.com/v1` unchanged. Dashboard pickup unchanged (`release=grafana-dashboards`). |
| **Kyverno** | 3.8.2 → 3.9.2 (v1.18 → v1.19) | **`kyverno.io/v1` ClusterPolicy is now deprecated** (still served; apply warns). LLZ has two: `objProxy/obj-proxy/kyverno-harbor-ca.yaml`, `imageSignature/kyverno-verify-llz-image-signature.yaml`. See follow-up 2. |
| **Istio** | 1.30.3 → 1.30.8 | Patch. The 6.4.3 runtime upgrade restarts outdated sidecars, so meshed LLZ pods roll once. |
| **external-secrets** | 2.9.0 → 2.14.0 | ClusterGenerator now used by apl-core itself (#3592/#3628) for platform passwords. |
| **sealed-secrets, cert-manager, Harbor, CNPG, otel-operator** | patch/minor | No API LLZ writes changed. |

### 4. Other upstream changes checked and found to be no-ops

- **Runtime upgrades:**
  - 6.4.0 deletes the Gitea StatefulSets. LLZ runs Gitea disabled.
  - 6.5.0 deletes `tty-*` RoleBindings and the `otomi-operator` Application. LLZ references neither.
- **Team RBAC:**
  - `cluster-admin` and `tty-admin` were dropped from team bindings (#3729, #3735).
  - The exported kubeconfig SA was renamed, and console-downloaded team kubeconfigs now **expire**. LLZ only sets `downloadKubeconfig: true`.
- **Team hostname ValidatingAdmissionPolicy (#3598):** it matches only Gateway API routes in `type: team` namespaces. LLZ creates none.
- **EndpointSlice ban in team AppProjects (#3770) and `ndots:1` (#3744):** LLZ ships no such manifests and no short-name repo URLs.
- **Kubernetes support range:** now 1.32–1.37. LLZ pins 1.34.
- **SOPS removed (values-change 72):** `apl-sops-secrets` appears in LLZ only in historical comments.
- **Generated platform secrets moved to ESO (#3592):** `harbor-admin-password` and `keycloak-initial-admin` keep their names and keys.
- **The Console admin Secret:** it is `platform-admin-initial-credentials` in `apl-secrets`. LLZ's runbook had named a `platform-admin-credentials` Secret that never existed on managed; it now reads the name from the `welcome` ConfigMap.
- **Pre-upgrade action:** none is listed for 6.4.x or 6.5.x. 6.4.0 also *removed* the 6.1 Argo `Force=true,Replace=true` annotation from its own chart. `prepare-apl-upgrade` stays for 6.0.x clusters (the floor is still 6.0.0).

## Support floor vs. target

- `BaselineAplChartVersion` = `v6.5.1` — the version this release **targets**.
- The floor stays at `6.0.0`. Nothing above makes LLZ 6.5-only. In particular, §1's policy is written to be correct on 6.3 as well, so a lagging pin is minor drift: a warning, not a block.

## Follow-ups (not done here)

1. **Fail loudly if the issuer is ever Dex.** If Linode switches a managed cluster to
   `otomi.oidc.authenticationLayer: dex`, `SSO_ISSUER` becomes `https://dex.<domain>`.
   `ManagedDomainFromIssuer` then returns "", and the OpenBao team steps skip with
   only a warning, while `llz apl user` and `keycloak-configure` target a Keycloak
   that may not exist. otomi-api now exposes `AUTH_PROVIDER` (6.5.1,
   `values/otomi-api/otomi-api.gotmpl`). `identityconfig` and `assertidentity` should
   read it next to `SSO_ISSUER` and fail on anything but `keycloak`.
2. **Migrate the two `kyverno.io/v1` ClusterPolicies** to the `policies.kyverno.io`
   types before Kyverno stops serving v1.
3. **`prepare-apl-upgrade` on ≥ 6.4.** Decide whether its annotation, now live-only
   state that no chart declares, is inert or forces a Replace on every operator sync.
   If it forces a Replace, gate the step on the running operator being < 6.1.0.

## Lab checklist before promoting past lab

1. After the operator reports v6.5.1 (`llz ci assert-apl-deployed-version`):
   `llz ci assert-openbao-audit` is green. This is the §1 regression.
2. `llz ci assert-network-enforcement` still reports enforcement observed, not
   inconclusive. This exercises the probe admission in §1.
3. `kubectl -n monitoring get networkpolicy` lists apl-core's `loki-*-platform-policy`
   **and** `loki-gateway-allow-llz-pushers`. Loki ingest from `otel/platform-logs` is
   still flowing.
4. `llz ci team-login-smoke` passes. Its platform-admin write direct-grants with
   `keycloak/keycloak-initial-admin`, so it checks that the master-realm admin
   password survived values-change 73's move of generated secrets to ESO.
5. `kubectl -n git-server get svc git-server` is NotFound on a migrated cluster.
   Expected; the re-bootstrap must say so and must not burn its budget.
6. Argo CD: watch for a repo-server↔redis `WRONGPASS` flap across the 9 → 10 chart
   move.
