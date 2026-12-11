{{/*
Expand the name of the chart.
*/}}
{{- define "bin-packing.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
*/}}
{{- define "bin-packing.fullname" -}}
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
{{- define "bin-packing.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels
*/}}
{{- define "bin-packing.labels" -}}
helm.sh/chart: {{ include "bin-packing.chart" . }}
{{ include "bin-packing.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Selector labels
*/}}
{{- define "bin-packing.selectorLabels" -}}
app.kubernetes.io/name: {{ include "bin-packing.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
Name of the resources of the bin-packing scheduler.
*/}}
{{- define "bin-packing.scheduler.fullname" -}}
{{- printf "%s-%s" (include "bin-packing.fullname" .) .Values.scheduler.name | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Labels of the bin-packing scheduler.
*/}}
{{- define "bin-packing.scheduler.labels" -}}
{{ include "bin-packing.labels" . }}
app.kubernetes.io/component: scheduler
{{- end }}

{{/*
Selector labels of the bin-packing scheduler.
*/}}
{{- define "bin-packing.scheduler.selectorLabels" -}}
{{ include "bin-packing.selectorLabels" . }}
app.kubernetes.io/component: scheduler
{{- end }}
