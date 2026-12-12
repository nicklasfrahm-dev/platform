# Service 🚀

This chart is a general purpose chart to deploy a service to Kubernetes. It can be used to deploy webservices, queue workers and other workloads that are built to be cloud-native.

## Features ✨

- **Automatic port injection via `PORT` environment variable 🔌**  
  By default, the chart will set the `PORT` environment variable to set your applications internal port. If your application does not support this, you can configure the port via the `service.containerPort` value.

- **TLS via Gateway API 🔒**  
  Automatically configures TLS termination using Gateway API when `expose.enabled` is set to `true`. You can specify the full host name via `expose.host`, let the chart generate the host name automatically based on the cluster domain and release name, following the pattern `<release-name>.<cluster>.nicklasfrahm.dev` or only customize the subdomain via `expose.hostPrefix`.

- **Horizontal Pod Autoscaling 📈**  
  By default, a Horizontal Pod Autoscaler (HPA) is created to automatically scale your service based on 90% memory utilization and 100% CPU utilization. You can customize the HPA settings or disable it entirely via the `autoscaling.enabled` values.

- **Resource requests and limits ⚡**  
  By default, the chart will set CPU requests and memory requests that match the memory limits to prevent throttling and memory overcommit. You can customize these settings via the `resources` value.

- **Go memory limit 🧠**  
  The chart sets `GOMEMLIMIT` to 90% of the memory limit, but keeps at least 16 MiB outside of it, so that the garbage collector of Go programs reclaims memory before the container is OOM killed. Programs not written in Go ignore it. You can customize this via the `runtime.go.memoryLimit` value or set `GOMEMLIMIT` yourself via `env`.

- **OpenTelemetry 🔭**  
  The chart sets `OTEL_SERVICE_NAME`, `OTEL_EXPORTER_OTLP_ENDPOINT`, `OTEL_EXPORTER_OTLP_PROTOCOL` and `OTEL_RESOURCE_ATTRIBUTES`, so that OpenTelemetry SDKs send their telemetry over OTLP/gRPC to the cluster-internal relay of the `monitoring-client` chart, which ships it on to `monitoring-server`. Programs without an OpenTelemetry SDK ignore them. You can customize this via the `telemetry` value or set the variables yourself via `env`.

- **Secrets via up 🔑**  
  Secrets set with `up secret set KEY --env <environment> --svc <release name>` are synced by the External Secrets Operator from the folder `/<tenant>/<release name>` of the `infisical` ClusterSecretStore into the Secret `<release name>-secrets`, which the container receives as environment variables. They take precedence over `env.fromLiterals`. Pods pick up changed secrets when they restart. You can customize or disable this via the `secrets` value.

- **Workload identity 🪪**  
  Every service runs as a ServiceAccount of its own, named after the release. Projected tokens of it for other audiences are mounted at `/var/run/secrets/tokens/<name>` via the `serviceAccountTokens` value, so that the service can sign in to systems that verify them with the public keys of the cluster's issuer, such as Infisical, without a password.

- **Volumes 🗂️**  
  Services that need writable space, such as for caches or temporary files, get volumes via the `volumes` value, which is keyed by the name of the volume. Volumes of the type `EmptyDir` are mounted at their `mountPath`, kept in memory if their `medium` is `Memory` and limited to their `sizeLimit` if set. Their content is lost when the pod is replaced. The `cloudrun-service` module reads the same value for services on Cloud Run.

- **Liveness, Readiness and Startup probes 🩺**  
  The chart expects your application to expose `/ready`, `/live` and `/startup` endpoints for health checks. You can customize the probe settings or disable them entirely via the `probes` value.

- **Pod Disruption Budgets 💥**  
  The chart will create a Pod Disruption Budget (PDB) to ensure that a minimum number of pods are always available during voluntary disruptions. You can customize the PDB settings via the `reliability.maxUnavailable` value, which defaults to `50%`.

- **Graceful termination 🛑**  
  Terminating pods keep serving for 30 seconds via a `preStop` sleep before they receive `SIGTERM`, so that load balancers stop routing traffic to them first. The pod's `terminationGracePeriodSeconds` is the sum of this delay and the time the application gets to shut down, which defaults to 30 seconds. You can customize this via `lifecycle.loadBalancerPropagationDelay` and `lifecycle.terminationGracePeriod`.
