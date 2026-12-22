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

{{/*
A template of the External Secrets Operator that renders the PEM block of
type (index . 1) in its data key (index . 0) as the standard base64 of its DER,
which is how Go encodes []byte in JSON: the body of the PEM block.
*/}}
{{- define "kagent-umbrella.pemBody" -}}
{{- printf "{{ index . %q | replace %q \"\" | replace %q \"\" | nospace }}" (index . 0) (printf "-----BEGIN %s-----" (index . 1)) (printf "-----END %s-----" (index . 1)) -}}
{{- end }}

{{/* The issuer of the ServiceAccount tokens of the cluster. */}}
{{- define "kagent-umbrella.issuer" -}}
{{- .Values.apiAuthentication.issuer | default (printf "https://oidc.%s.%s" .Values.platform.cluster .Values.platform.domain) -}}
{{- end }}
