{{/*
Expand the name of the chart.
*/}}
{{- define "shop.name" -}}
{{- .Chart.Name | trunc 63 }}
{{- end }}

{{- define "shop.labels" -}}
app: {{ include "shop.name" . }}
{{ include "common.labels" . }}
{{- end }}
