{{/*
Return the full name for the chart
*/}}
{{- define "radar.fullname" -}}
{{- include "bjw-s.common.lib.chart.names.fullname" . -}}
{{- end -}}

{{/*
Return the chart name
*/}}
{{- define "radar.name" -}}
{{- include "bjw-s.common.lib.chart.names.name" . -}}
{{- end -}}
