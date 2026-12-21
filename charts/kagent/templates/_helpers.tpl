{{/*
Templates are global across subcharts, so the helpers of this chart are
prefixed with kagent-umbrella instead of kagent, which the kagent subchart uses.
*/}}

{{/* Common labels. */}}
{{- define "kagent-umbrella.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | quote }}
app.kubernetes.io/instance: {{ .Release.Name | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service | quote }}
app.kubernetes.io/part-of: "kagent"
{{- end }}

{{/* The issuer of the ServiceAccount tokens of the cluster. */}}
{{- define "kagent-umbrella.issuer" -}}
{{- .Values.apiAuthentication.issuer | default (printf "https://oidc.%s.%s" .Values.platform.cluster .Values.platform.domain) -}}
{{- end }}
