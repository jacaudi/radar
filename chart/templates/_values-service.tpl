{{/*
Build service structure from flat values
*/}}
{{- define "radar.values.service" -}}
service:
  main:
    controller: main
    type: {{ .Values.service.type }}
    ports:
      http:
        port: {{ .Values.service.port }}
        targetPort: 8080
        protocol: HTTP
      metrics:
        port: {{ .Values.service.metricsPort }}
        targetPort: 9090
        protocol: HTTP
{{- end -}}
