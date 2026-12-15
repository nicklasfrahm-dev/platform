# Provisioning a cluster

This guide provisions a new Talos cluster and hands it over to ArgoCD, using `stg-nue01` as the example.

## Naming

| Thing           | Format                           | Example                                   |
| --------------- | -------------------------------- | ----------------------------------------- |
| Cluster         | `<environment>-<location>`       | `stg-nue01`                               |
| Talos directory | `clusters/<location>`            | `clusters/nue01`                          |
| Node            | `<provider>-<location>-k8s-NNNN` | `ncp-nue01-k8s-0001`                      |
| Node hostname   | `<node>.srv.<domain>`            | `ncp-nue01-k8s-0001.srv.nicklasfrahm.dev` |
| API endpoint    | `<cluster>.<domain>:6443`        | `stg-nue01.nicklasfrahm.dev:6443`         |
| OIDC issuer     | `oidc.<cluster>.<domain>`        | `oidc.stg-nue01.nicklasfrahm.dev`         |
| Other hostnames | `<name>.<cluster>.<domain>`      | `argocd.stg-nue01.nicklasfrahm.dev`       |

## DNS

Two records are created manually before the cluster exists. All other records are created by external-dns.

| Record                    | Type                                        | Why it is manual                                                                                                                                                  |
| ------------------------- | ------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `<cluster>.<domain>`      | `A` to the public IPs of the control planes | The API endpoint must resolve before the nodes are configured.                                                                                                    |
| `oidc.<cluster>.<domain>` | `CNAME` to `<cluster>.<domain>`             | Infisical fetches the service account keys from it, which External Secrets needs to sign in, and external-dns gets its Cloudflare token through External Secrets. |

external-dns publishes the hostnames of the routes of each Gateway and points them at the `external-dns.kubernetes.io/target` annotation of the Gateway, which the `gateway` chart sets to `<cluster>.<domain>`. The address of a Gateway may be private, such as the LB-IPAM address `172.29.0.1` of `prd-cph02`, so it is never published directly.

## Machines

Add each node to [`deploy/machines/`](../deploy/machines) with its vendor, model and the MAC addresses of its interfaces. Nodes booted from the Talos ISO are in maintenance mode, and their hardware can be read without credentials:

```bash
talosctl -n <ip> -e <ip> get disks --insecure
talosctl -n <ip> -e <ip> get links --insecure
```

## Talos

1. Create `clusters/<location>/meta.yaml` with the name, the endpoint `https://<cluster>.<domain>:6443`, the domain, the pinned `talosVersion` and `kubernetesVersion`, the OIDC settings and the pools of nodes.
2. Copy the patches of a similar cluster to `clusters/<location>/patches/` and adjust them, in particular the install disk in `10-role-cp-disk.yaml`. `10-role-cp-issuer.yaml` sets the service account issuer to `https://oidc.<cluster>.<domain>` and advertises the public JWKS at `https://oidc.<cluster>.<domain>/openid/v1/jwks`, instead of the API endpoint and a node address.
3. Generate the secret bundle and the configs. `secrets.yaml` is encrypted with git-crypt when it is committed.

   ```bash
   up talos gen <location>
   ```

4. Copy the Kubernetes CA, `certs.k8s.crt` of `secrets.yaml` decoded from base64, to `certificateAuthority` in `meta.yaml`.
5. Apply the configs, which installs Talos on the nodes in maintenance mode, and bootstrap etcd on exactly one control plane once the nodes run from disk.

   ```bash
   up talos apply <location>
   talosctl --talosconfig clusters/<location>/talosconfig -n <ip> -e <ip> bootstrap
   ```

6. Import the secret bundle into up, so that it rolls out the cluster whenever a push changes its directory. Clusters without an imported bundle are skipped and must be applied manually.

   ```bash
   up cluster import <location>
   ```

Cilium is installed by an inline manifest of the control plane config. The install job skips the install once the `cilium` DaemonSet exists, so that it never fights the release that ArgoCD manages later.

## GitOps

Create the releases in `deploy/clusters/<cluster>/` and the values in `deploy/services/<release>/20-cluster-<cluster>.yml`, usually by copying a similar cluster:

| Release                | Values specific to the cluster                                                       |
| ---------------------- | ------------------------------------------------------------------------------------ |
| `argocd-apps`          | `cluster: <cluster>` and the enabled tenants                                         |
| `argocd`               | `url` and `httpRoute.hostname` of `argocd.<cluster>.<domain>`                        |
| `cilium`               | `defaultLBServiceIPAM: nodeipam` for clusters without a BGP peer                     |
| `public-web-gateway`   | The hostnames served by the Gateway, including `oidc.<cluster>.<domain>`             |
| `oidc-discovery-proxy` | The prefix `oidc.<cluster>`                                                          |
| `external-secrets`     | The `identityId` of the machine identity of the cluster, see [Infisical](#infisical) |
| `external-dns`         | None, see [external-dns](#external-dns)                                              |

Add `https://argocd.<cluster>.<domain>/auth/callback` to the redirect URIs of the `argocd` client of Dex in [`deploy/services/dex/00-base.yml`](../deploy/services/dex/00-base.yml).

## ArgoCD

ArgoCD cannot deploy itself, so `argocd` and `argocd-apps` are applied once by hand, rendered with the same value files as the `ApplicationSet` of [`argocd-apps`](../charts/argocd-apps/templates/applicationset.yaml): `00-base.yml`, `10-env-<environment>.yml`, `20-cluster-<cluster>.yml`, `30-tenant-<tenant>.yml` and the release file, plus the injected `platform` values. Leave out the `HTTPRoute` and `SecurityPolicy` of `argocd` until envoy-gateway has installed their CRDs.

```bash
kubectl create namespace argocd
kubectl apply --server-side -f argocd.yaml
kubectl apply --server-side -f argocd-apps.yaml
```

The `ApplicationSet`s read `deploy/clusters/<cluster>/` from `main`, so they only create Applications once the releases are merged. ArgoCD then adopts the Cilium installed by Talos and deploys everything else. If LoadBalancer Services stay `<pending>` after ArgoCD applied the Cilium values, restart `cilium-operator`, which only reads its config on start.

## Infisical

Each cluster has a machine identity in the Infisical project `platform` that External Secrets signs in as. External Secrets cannot request projected tokens yet and uses the long-lived token of its ServiceAccount, whose issuer is always `kubernetes/serviceaccount`. Configure its JWT Auth with:

| Field              | Value                                             |
| ------------------ | ------------------------------------------------- |
| Configuration type | JWKS                                              |
| JWKS URL           | `https://oidc.<cluster>.<domain>/openid/v1/jwks`  |
| Issuer             | `kubernetes/serviceaccount`                       |
| Subject            | `system:serviceaccount:platform:external-secrets` |
| Audiences          | Empty                                             |

The identity of up uses a projected token instead, so it is bound to the issuer of its cluster and the audience `infisical`.

## external-dns

external-dns creates the records of all hostnames except the two [created manually](#dns). Deploy it to the `platform` tenant with `deploy/clusters/<cluster>/platform/external-dns.yml`, which needs no values of its own: `argocd-apps` injects the cluster, which external-dns uses as the owner of its records, so that clusters sharing the zone only change their own records. Without the cluster it only logs the changes.

It reads the Cloudflare token `CF_API_TOKEN` from the secrets of the release in Infisical, which External Secrets syncs into the cluster. Store it once the store of the cluster is ready:

```bash
up secret set CF_API_TOKEN --env <environment> --svc external-dns
```

external-dns only changes records that it owns, which it marks with a `TXT` record such as `cname-<hostname>`. Do not create records for the hostnames of routes manually, as external-dns does not take them over. Delete such a record instead, and external-dns recreates it within a minute.
