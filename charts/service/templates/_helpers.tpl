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
matchers enabled in autoscaling.prometheus.autoInject. Label names are
sanitized the same way Prometheus maps pod labels to series labels.
*/}}
{{- define "service.prometheusQuery" -}}
{{- $autoInject := .Values.autoscaling.prometheus.autoInject -}}
{{- $matchers := list -}}
{{- if $autoInject.namespace -}}
{{- $matchers = append $matchers (printf "namespace=%q" .Release.Namespace) -}}
{{- end -}}
{{- if $autoInject.deployment -}}
{{- $selector := include "service.selectorLabels" . | fromYaml -}}
{{- range $key := keys $selector | sortAlpha -}}
{{- $matchers = append $matchers (printf "%s=%q" (regexReplaceAll "[^a-zA-Z0-9_]" $key "_") (get $selector $key)) -}}
{{- end -}}
{{- end -}}
{{- .Values.autoscaling.prometheus.query | replace "{}" (printf "{%s}" (join "," $matchers)) -}}
{{- end }}
