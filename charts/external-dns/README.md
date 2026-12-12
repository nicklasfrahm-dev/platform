# external-dns Helm Chart

A Helm chart for deploying [ExternalDNS](https://github.com/kubernetes-sigs/external-dns) with Cloudflare as the DNS provider.

## Overview

- **Provider**: Cloudflare, authenticated with the API token `CF_API_TOKEN`.
- **Policy**: `sync`, so records are also deleted when their source is removed.
- **Ownership**: The TXT registry's owner ID is the cluster name (`global.platform.cluster`, injected by `argocd-apps`), so clusters sharing a zone only touch the records they own. Without it, ExternalDNS runs with `--dry-run` and only logs changes.
- **Sources**: `Service` and Gateway API `HTTPRoute` resources within `nicklasfrahm.dev`.

## Secrets

The Cloudflare API token is stored in Infisical and synced by the External Secrets Operator from the folder `/<tenant>/<release name>` into the Secret `<release name>-secrets`:

```bash
up secret set CF_API_TOKEN --env <environment> --svc external-dns
```

The token needs the permissions `Zone:Read` and `DNS:Edit` on the managed zones.

## Installation

Add the release to a cluster, for example `deploy/clusters/<cluster>/platform/external-dns.yml`:

```yaml
chart:
  name: external-dns
  tag: 1.0.0
```

The release must be named `external-dns`, as the container reads its token from the Secret `external-dns-secrets`.
