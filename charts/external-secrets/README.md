# external-secrets Helm Chart

A Helm chart for deploying the [External Secrets Operator](https://external-secrets.io) with a `ClusterSecretStore` for Infisical.

## Overview

The secrets of services are managed with `up secret`, which stores them in Infisical in the folder `/<tenant>/<service>` of the environment of the platform, such as `prd`. The `service` chart creates an `ExternalSecret` per service that syncs this folder from the `ClusterSecretStore` `infisical` into the Secret `<service>-secrets`.

This chart deploys:

- **external-secrets**: The operator with its CRDs, webhook and certificate controller.
- **ClusterSecretStore `infisical`**: Reads the environment `platform.environment` of the Infisical project `infisical.projectSlug`. It is disabled by default and requires `infisical.projectSlug` and `infisical.identityId` once enabled.

## Authentication

The store signs in without a password as a read-only machine identity with JWT Auth. External Secrets cannot request projected tokens for Infisical yet, so Kubernetes issues a token of the ServiceAccount `external-secrets` into the Secret `infisical-service-account-token`. The token does not expire and is revoked by deleting the Secret.

Configure JWT Auth of the machine identity with:

| Field              | Value                                                  |
| ------------------ | ------------------------------------------------------ |
| Configuration type | JWKS                                                   |
| JWKS URL           | `https://oidc.prd-cph02.nicklasfrahm.dev/openid/v1/jwks`   |
| Issuer             | `kubernetes/serviceaccount`, the issuer of such tokens |
| Subject            | `system:serviceaccount:platform:external-secrets`      |
| Audiences          | Empty, as such tokens have none                        |
