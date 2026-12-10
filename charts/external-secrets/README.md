# external-secrets Helm Chart

A Helm chart for deploying the [External Secrets Operator](https://external-secrets.io) with a `ClusterSecretStore` for Infisical.

## Overview

The secrets of services are managed with `up secret`, which stores them in Infisical in the folder `/<tenant>/<service>` of the environment of the platform, such as `prd`. The `service` chart creates an `ExternalSecret` per service that syncs this folder from the `ClusterSecretStore` `infisical` into the Secret `<service>-secrets`.

This chart deploys:

- **external-secrets**: The operator with its CRDs, webhook and certificate controller.
- **ClusterSecretStore `infisical`**: Reads the environment `platform.environment` of the Infisical project `infisical.projectSlug`. It is disabled by default and requires `infisical.projectSlug` once enabled.

## Bootstrapping

The store authenticates as a read-only machine identity with Universal Auth, whose credentials bootstrap all other secrets and are therefore created by hand in the namespace of the release:

```bash
kubectl -n platform create secret generic infisical-universal-auth \
  --from-literal=clientId=<client ID> --from-literal=clientSecret=<client secret>
```
