{{/* Create chart name and version as used by the chart label. */}}
{{- define "service.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/* Common labels. */}}
{{- define "service.labels" -}}
helm.sh/chart: {{ include "service.chart" . | quote }}
{{ include "service.selectorLabels" . }}
app.kubernetes.io/version: {{ .Values.image.tag | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service | quote }}
app.nicklasfrahm.dev/cluster: {{ .Values.platform.cluster | quote }}
app.nicklasfrahm.dev/environment: {{ .Values.platform.environment | quote }}
app.nicklasfrahm.dev/location: {{ .Values.platform.location | quote }}
app.nicklasfrahm.dev/tenant: {{ .Values.platform.tenant | quote }}
{{- if .Values.commonLabels }}
{{ toYaml .Values.commonLabels }}
{{- end }}
{{- end }}

{{/* Selector labels. */}}
{{- define "service.selectorLabels" -}}
app.kubernetes.io/name: {{ .Release.Name | quote }}
app.kubernetes.io/instance: {{ .Release.Name | quote }}
{{- end }}

{{/*
PromQL query of the KEDA prometheus trigger. Every "{}" is replaced with the
matchers enabled in autoscaling.prometheus.autoInject. The Deployment's pods
are matched by name, <release>-<replicaset hash>-<suffix>; PromQL regexes are
fully anchored, so this does not match other Deployments sharing the prefix.
*/}}
{{- define "service.prometheusQuery" -}}
{{- $autoInject := .Values.autoscaling.prometheus.autoInject -}}
{{- $matchers := list -}}
{{- if $autoInject.namespace -}}
{{- $matchers = append $matchers (printf "namespace=%q" .Release.Namespace) -}}
{{- end -}}
{{- if $autoInject.deployment -}}
{{- $matchers = append $matchers (printf "pod=~%q" (printf "%s(-[a-z0-9]+){2}" (regexQuoteMeta .Release.Name))) -}}
{{- end -}}
{{- .Values.autoscaling.prometheus.query | replace "{}" (printf "{%s}" (join "," $matchers)) -}}
{{- end }}

{{/*
Number of bytes of a Kubernetes memory quantity, such as 256Mi, 1G or 0.5Gi.
Binary (Ki, Mi, Gi, Ti) and decimal (k, M, G, T) suffixes are supported.
*/}}
{{- define "service.bytes" -}}
{{- $quantity := toString . -}}
{{- $units := dict "" 1.0 "Ki" 1024.0 "Mi" 1048576.0 "Gi" 1073741824.0 "Ti" 1099511627776.0 "k" 1000.0 "M" 1000000.0 "G" 1000000000.0 "T" 1000000000000.0 -}}
{{- $number := regexFind "^[0-9]+(\\.[0-9]+)?" $quantity -}}
{{- $suffix := trimPrefix $number $quantity -}}
{{- if or (not $number) (not (hasKey $units $suffix)) -}}
{{- fail (printf "invalid memory quantity %q" $quantity) -}}
{{- end -}}
{{- mulf (float64 $number) (get $units $suffix) -}}
{{- end }}

{{/*
GOMEMLIMIT of the container, the soft memory limit of the Go runtime, derived
from resources.memory. It covers only memory managed by the Go runtime, while
the container's limit also counts memory outside of it, such as cgo
allocations, mapped files and kernel buffers. The limit therefore leaves a
share of the memory, but at least a minimum, as headroom:

  GOMEMLIMIT = memory - max(memory * (100 - percent) / 100, minHeadroomMiB)

Empty if disabled, without a memory limit, if GOMEMLIMIT is set through env,
or if no memory would be left for the heap.
*/}}
{{- define "service.goMemoryLimit" -}}
{{- $config := .Values.runtime.go.memoryLimit -}}
{{- $overridden := or (hasKey .Values.env.fromLiterals "GOMEMLIMIT") (hasKey .Values.env.fromSecrets "GOMEMLIMIT") -}}
{{- if and $config.enabled .Values.resources.memory (not $overridden) -}}
{{- $memory := include "service.bytes" .Values.resources.memory | float64 -}}
{{- $share := mulf $memory (divf (subf 100.0 (float64 $config.percent)) 100.0) -}}
{{- $minimum := mulf (float64 $config.minHeadroomMiB) 1048576.0 -}}
{{- $mebibytes := divf (subf $memory (maxf $share $minimum)) 1048576.0 | floor | int64 -}}
{{- if gt $mebibytes 0 -}}
{{- printf "%dMiB" $mebibytes -}}
{{- end -}}
{{- end -}}
{{- end }}
