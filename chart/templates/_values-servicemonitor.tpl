{{/*
Build serviceMonitor structure from flat values
*/}}
{{- define "radar.values.servicemonitor" -}}
{{- if .Values.metrics.serviceMonitor.enabled }}
serviceMonitor:
  main:
    enabled: true
    service:
      identifier: main
    {{- with .Values.metrics.serviceMonitor.labels }}
    labels:
      {{- toYaml . | nindent 6 }}
    {{- end }}
    endpoints:
      - port: metrics
        scheme: http
        path: /metrics
        interval: {{ .Values.metrics.serviceMonitor.interval }}
        scrapeTimeout: {{ .Values.metrics.serviceMonitor.scrapeTimeout }}
{{- end }}
{{- end -}}
