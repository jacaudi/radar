{{/*
Build ingress structure from flat values. Only the http port is routed:
/metrics is on the metrics port and stays off the ingress.
*/}}
{{- define "radar.values.ingress" -}}
{{- if .Values.ingress.enabled }}
ingress:
  main:
    enabled: true
    {{- with .Values.ingress.className }}
    className: {{ . }}
    {{- end }}
    {{- with .Values.ingress.annotations }}
    annotations:
      {{- toYaml . | nindent 6 }}
    {{- end }}
    hosts:
      {{- range .Values.ingress.hosts }}
      - host: {{ .host | quote }}
        paths:
          {{- range .paths | default (list (dict "path" "/" "pathType" "Prefix")) }}
          - path: {{ .path }}
            pathType: {{ .pathType | default "Prefix" }}
            service:
              identifier: main
              port: http
          {{- end }}
      {{- end }}
    {{- with .Values.ingress.tls }}
    tls:
      {{- toYaml . | nindent 6 }}
    {{- end }}
{{- end }}
{{- end -}}
