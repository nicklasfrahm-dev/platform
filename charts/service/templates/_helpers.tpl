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
