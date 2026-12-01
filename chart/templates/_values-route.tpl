{{/*
Build route structure from flat values. Every rule's backend is the API
service port (identifier main, port http); /metrics is on the metrics port
and stays off the route.
*/}}
{{- define "radar.values.route" -}}
{{- if .Values.route.enabled }}
route:
  main:
    enabled: true
    kind: HTTPRoute
    {{- with .Values.route.annotations }}
    annotations:
      {{- toYaml . | nindent 6 }}
    {{- end }}
    {{- with .Values.route.labels }}
    labels:
      {{- toYaml . | nindent 6 }}
    {{- end }}
    parentRefs:
      {{- toYaml (required "route.parentRefs must name at least one Gateway when route.enabled is true" .Values.route.parentRefs) | nindent 6 }}
    {{- with .Values.route.hostnames }}
    hostnames:
      {{- toYaml . | nindent 6 }}
    {{- end }}
    rules:
      {{- range .Values.route.rules | default (list (dict "matches" (list (dict "path" (dict "type" "PathPrefix" "value" "/"))))) }}
      - backendRefs:
          - identifier: main
            port: http
        {{- with .matches }}
        matches:
          {{- toYaml . | nindent 10 }}
        {{- end }}
        {{- with .filters }}
        filters:
          {{- toYaml . | nindent 10 }}
        {{- end }}
        {{- with .timeouts }}
        timeouts:
          {{- toYaml . | nindent 10 }}
        {{- end }}
      {{- end }}
{{- end }}
{{- end -}}
