{{/*
Expand the name of the chart.
*/}}
{{- define "scheduling.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
*/}}
{{- define "scheduling.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{/*
Create chart name and version as used by the chart label.
*/}}
{{- define "scheduling.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels
*/}}
{{- define "scheduling.labels" -}}
helm.sh/chart: {{ include "scheduling.chart" . }}
{{ include "scheduling.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Selector labels
*/}}
{{- define "scheduling.selectorLabels" -}}
app.kubernetes.io/name: {{ include "scheduling.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
Name of the resources of the bin-packing scheduler.
*/}}
{{- define "scheduling.scheduler.fullname" -}}
{{- printf "%s-%s" (include "scheduling.fullname" .) .Values.scheduler.name | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Labels of the bin-packing scheduler.
*/}}
{{- define "scheduling.scheduler.labels" -}}
{{ include "scheduling.labels" . }}
app.kubernetes.io/component: scheduler
{{- end }}

{{/*
Selector labels of the bin-packing scheduler.
*/}}
{{- define "scheduling.scheduler.selectorLabels" -}}
{{ include "scheduling.selectorLabels" . }}
app.kubernetes.io/component: scheduler
{{- end }}
