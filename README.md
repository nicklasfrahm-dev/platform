# Platform

The configuration and tooling for all of my infrastructure. It has three parts:

- **[Helm charts](#helm-charts)** in [`charts/`](./charts) describe what can be deployed.
- **[GitOps configuration](#gitops)** in [`deploy/`](./deploy) describes what is deployed where. ArgoCD and OpenTofu read it.
- **[Patches](#patches)** in [`patches/`](./patches) are small, reviewable changes to third-party repositories, built with Nix instead of maintained as forks.

## Repository layout

| Path                           | Purpose                                                                      |
| ------------------------------ | ---------------------------------------------------------------------------- |
| [`charts/`](./charts)          | Helm charts, published as OCI artifacts to `ghcr.io/nicklasfrahm-dev/charts` |
| [`deploy/`](./deploy)          | GitOps state: which chart versions run on which cluster, and their values    |
| [`patches/`](./patches)        | Nix-built patches for third-party repositories                               |
| [`actions/`](./actions)        | Reusable GitHub Actions, such as [`deploy`](./actions/deploy)                |
| [`clusters/`](./clusters)      | Talos cluster definitions, managed with [`up talos`](./cmd/up#talos)         |
| [`modules/`](./modules)        | OpenTofu modules, such as [`cloudrun-service`](./modules/cloudrun-service)   |
| [`cmd/`](./cmd)                | Go CLIs: `up`, `cloud`, `nodeprofiler`, `vllm-bench`                         |
| [`docs/`](./docs)              | Further documentation                                                        |
| [`config.yaml`](./config.yaml) | Global settings, such as the DNS zone and the Kubernetes OIDC issuer         |

## Helm charts

Each directory in [`charts/`](./charts) is one chart. Most are thin umbrella charts around an upstream chart: they pin the upstream version and set opinionated defaults. Other charts are written from scratch for this platform, for example `argocd-apps`, `authz`, `gateway` and `service`.

| Chart                  | Description                                                                                              |
| ---------------------- | -------------------------------------------------------------------------------------------------------- |
| `argocd`               | ArgoCD for continuous delivery                                                                           |
| `argocd-apps`          | One ArgoCD `ApplicationSet` per tenant, generated from `deploy/` ([details](#how-argocd-finds-releases)) |
| `authz`                | RBAC roles within the cluster                                                                            |
| `bgp-loadbalancing`    | BGP load balancing via Cilium                                                                            |
| `bin-packing`          | A bin-packing `MostAllocated` scheduler that all pods are assigned to, and the descheduler to repack     |
| `cert-manager`         | cert-manager                                                                                             |
| `cilium`               | Cilium CNI                                                                                               |
| `cnpg-operator`        | CloudNativePG operator                                                                                   |
| `cnpg-cluster`         | A CloudNativePG PostgreSQL cluster                                                                       |
| `dex`                  | Dex for SSO and identity management                                                                      |
| `envoy-gateway`        | Envoy Gateway                                                                                            |
| `gateway`              | A Kubernetes Gateway for ingress traffic                                                                 |
| `grafana`              | Grafana                                                                                                  |
| `kagent`               | kagent AI agents on Agent Substrate, which runs them in gVisor sandboxes                                 |
| `keda`                 | KEDA event-driven autoscaling, with an HA in-memory Prometheus for label-discovered scaling metrics      |
| `kraut`                | Kubernetes-native DHCP server for Talos nodes, with its `metal.nicklasfrahm.dev` CRDs                    |
| `kserve`               | KServe model serving                                                                                     |
| `llm`                  | A large language model served by vLLM on KServe                                                          |
| `metrics-server`       | Kubernetes Metrics Server                                                                                |
| `monitoring-client`    | Ships cluster logs and metrics to the OTEL gateway via Grafana's `k8s-monitoring`                        |
| `monitoring-server`    | Loki, Mimir, Tempo and an Alloy OTEL gateway                                                             |
| `nvidia-device-plugin` | NVIDIA device plugin                                                                                     |
| `oidc-discovery-proxy` | Exposes the cluster's OIDC discovery endpoints publicly                                                  |
| `rook-ceph`            | Rook Ceph operator                                                                                       |
| `rook-ceph-cluster`    | A Rook Ceph cluster                                                                                      |
| `service`              | A generic service: Deployment, Service, HTTPRoute, HPA, PDB and secret env                               |

### Chart CI and publishing

The [Helm workflow](./.github/workflows/helm.yaml) checks every pull request:

- **Lint:** `helm lint --strict` runs on every chart.
- **Diff:** `helm template` renders each changed chart on `main` and on the PR. The diff is posted as a PR comment.
- **Version:** each changed chart must have a new `version` in `Chart.yaml`. Otherwise the check fails.

When a PR is merged to `main`, each changed chart is packaged and pushed to `oci://ghcr.io/nicklasfrahm-dev/charts`. A version is never overwritten, so every change needs a version bump. Bump the version once per PR, starting from the version on `main`.

To render a chart locally:

```bash
helm dependency build charts/grafana
```

```bash
helm template grafana charts/grafana -f deploy/services/grafana/00-base.yml
```

## GitOps

[`deploy/`](./deploy) is the source of truth for what runs on each cluster. ArgoCD syncs it automatically from `main`, so a merged PR is a deployment.

```
deploy/
├── clusters/<cluster>/<tenant>/<release>.yml   # what runs where, and which chart version
├── services/<release>/*.yml                    # values for each release, layered
├── infra/                                      # OpenTofu root modules (e.g. Cloud Run)
└── config/                                     # host-level config (BIRD, HAProxy, nftables, …)
```

### Clusters and tenants

Each cluster is named `<environment>-<location>`, for example `prd-cph02` or `stg-nue01`. Each directory directly under a cluster is a **tenant**. A tenant maps to a namespace of the same name, such as `argocd`, `kube-system`, `platform` or `monitoring-system`.

Each tenant must be enabled in the `argocd-apps` values for that cluster, for example in [`deploy/services/argocd-apps/20-cluster-prd-cph02.yml`](./deploy/services/argocd-apps/20-cluster-prd-cph02.yml). These values also control namespace creation, namespace labels such as Pod Security levels, and whether auto-sync is on.

### Release files

A release is one YAML file at `deploy/clusters/<cluster>/<tenant>/<release>.yml`. It names the chart and the chart version to deploy:

```yaml
# deploy/clusters/prd-cph02/platform/grafana.yml
chart:
  name: grafana
  tag: 0.2.3
```

The file name is the release name, and the release name can differ from the chart name. This lets one chart be deployed several times. For example, `public-web-gateway.yml` deploys the `gateway` chart, and `speedtest-exporter.yml` deploys the generic `service` chart.

### Values layering

The values for release `<release>` are merged from these files, lowest precedence first. Missing files are skipped.

| File                                                 | Scope                                 |
| ---------------------------------------------------- | ------------------------------------- |
| `deploy/services/<release>/00-base.yml`              | Every cluster                         |
| `deploy/services/<release>/10-env-<environment>.yml` | One environment (`dev`, `stg`, `prd`) |
| `deploy/services/<release>/20-cluster-<cluster>.yml` | One cluster                           |
| `deploy/services/<release>/30-tenant-<tenant>.yml`   | One tenant                            |
| `deploy/clusters/<cluster>/<tenant>/<release>.yml`   | This release only                     |

Every release also gets these values, so charts don't need to repeat them:

```yaml
platform:
  cluster: prd-cph02
  environment: prd
  location: cph02
  tenant: platform
  domain: nicklasfrahm.dev
```

### How ArgoCD finds releases

Each cluster runs two releases in its `argocd` tenant: `argocd` itself and `argocd-apps`. For each enabled tenant, the [`argocd-apps`](./charts/argocd-apps/templates/applicationset.yaml) chart creates an `ApplicationSet`. It uses a Git file generator on `deploy/clusters/<cluster>/<tenant>/**.yml` and creates one `Application` per release file. Each `Application`:

- pulls the chart from `ghcr.io/nicklasfrahm-dev/charts` at the version in the release file,
- reads the layered values files from this repository at `main`,
- syncs automatically, with prune and self-heal, using server-side apply.

### Making changes

- **Change a chart:** edit `charts/<chart>/` and bump `version` in `Chart.yaml`. In the same PR, update `chart.tag` in each `deploy/clusters/<cluster>/<tenant>/<release>.yml` that should use the new version. The release can only sync after the merge, when the chart has been published.
- **Change only values:** edit `deploy/services/<release>/`. No chart version bump is needed.
- **Add a release:** add values under `deploy/services/<release>/` and a release file under the target cluster and tenant. If the tenant is new, enable it in the `argocd-apps` values for that cluster.

### Deploying new images

The [`deploy`](./actions/deploy) action lets other repositories roll out new image tags through GitOps. It writes `image.tag` to `deploy/services/<service>/10-env-<environment>.yml`, commits the change to `main`, and records a GitHub deployment in the calling repository. ArgoCD then rolls out the change.

```yaml
permissions:
  deployments: write

jobs:
  deploy:
    runs-on: ubuntu-latest
    steps:
      - uses: nicklasfrahm-dev/platform/actions/deploy@main
        with:
          service: my-service
          environment: prd
          tag: ${{ github.ref_name }}
          github-ssh-key: ${{ secrets.GITOPS_SSH_PRIVATE_KEY }}
```

The [Deploy workflow](./.github/workflows/deploy.yaml) can also be run manually (`workflow_dispatch`) with the same inputs.

### Beyond Kubernetes: Cloud Run

Releases of the `service` chart can also run on Google Cloud Run. If `deploy/services/<release>/00-base.yml` sets `platform.target: GoogleCloudRunService`, the release is deployed by the [`cloudrun-service`](./modules/cloudrun-service) OpenTofu module ([`deploy/infra/prd-cloudrun-services`](./deploy/infra/prd-cloudrun-services)), not by ArgoCD. The release uses the same release files and values layers. In this case the tenant directory is the GCP project ID. A cluster directory, such as `deploy/clusters/prd-cbf01/`, may have no Kubernetes cluster behind it and only declare Cloud Run services.

To plan or apply an OpenTofu root module:

```bash
make opentofu-plan OPENTOFU_ROOT_MODULE=deploy/infra/prd-cloudrun-services
```

## Patches

Some third-party repositories need changes that upstream doesn't provide. [`patches/`](./patches) keeps these changes as plain `.patch` files applied with Nix, instead of as maintained forks:

```
patches/<org>/<repo>/README.md     # why the patches exist
patches/<org>/<repo>/package.nix   # pins upstream, applies the patches, exposes build outputs
patches/<org>/<repo>/*.patch       # unified diffs against upstream
```

`package.nix` pins the exact upstream revision. To upgrade upstream, bump the revision and hash, then check that the patches still apply. All entry points build against the same nixpkgs, pinned in [`patches/nixpkgs.nix`](./patches/nixpkgs.nix).

CI in [`ci.yaml`](./.github/workflows/ci.yaml) runs at two points:

- **On pull requests**, `nix-build patches/ci.nix` builds every derivation output of every `package.nix`.
- **On pushes to `main` that touch `patches/`**, `patches/publish.nix` runs every output whose name starts with `publish`, after logging in to GHCR. This publishes artifacts such as container images.

Current patches:

- [`nicklasfrahm-dev/sbc-amlogic`](./patches/nicklasfrahm-dev/sbc-amlogic) is a Talos overlay for the Hardkernel ODROID-C4. It builds flashable Talos disk images and publishes the matching installer image to `ghcr.io/nicklasfrahm-dev/images/talos-installer/odroid-c4`.
- [`nicklasfrahm-dev/sbc-rockchip`](./patches/nicklasfrahm-dev/sbc-rockchip) is a Talos overlay for the FriendlyElec NanoPi R5S. It builds an installer SD card that installs Talos to the NVMe and publishes the matching installer image to `ghcr.io/nicklasfrahm-dev/images/talos-installer/nanopi-r5s`.

Both build against the Talos release in [`patches/nicklasfrahm-dev/talos.json`](./patches/nicklasfrahm-dev/talos.json), which up's `TalosRelease` task keeps current.

See [`patches/README.md`](./patches/README.md) for the full conventions.

## Further documentation

- [Quickstart](./docs/quickstart.md): set up `kubectl` with the `cloud` CLI
- [API](./docs/api.md)
- [Provisioning](./docs/provisioning.md): add a Talos cluster, its DNS records and its Infisical identity
- [IPAM](./docs/ipam.md) and [storage](./docs/storage.md)
- [LLM inference benchmarks](./docs/benchmark.md): vLLM on KServe on an RTX 3090 at `llm.prd-cph02.nicklasfrahm.dev`
