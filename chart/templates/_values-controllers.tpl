{{/*
Build controllers structure from flat values
*/}}
{{- define "radar.values.controllers" -}}
controllers:
  main:
    type: deployment
    replicas: {{ .Values.controller.replicas }}
    strategy: {{ .Values.controller.strategy }}
    {{- if .Values.podDisruptionBudget.enabled }}
    podDisruptionBudget:
      {{- if .Values.podDisruptionBudget.minAvailable }}
      minAvailable: {{ .Values.podDisruptionBudget.minAvailable }}
      {{- else }}
      maxUnavailable: {{ .Values.podDisruptionBudget.maxUnavailable | default 1 }}
      {{- end }}
    {{- end }}
    containers:
      main:
        image:
          repository: {{ .Values.image.repository }}
          tag: {{ .Values.image.tag | default (printf "v%s" .Chart.AppVersion) | quote }}
          pullPolicy: {{ .Values.image.pullPolicy }}
        {{- with .Values.env }}
        env:
          {{- toYaml . | nindent 10 }}
        {{- end }}
        {{- with .Values.envFrom }}
        envFrom:
          {{- toYaml . | nindent 10 }}
        {{- end }}
        resources:
          {{- toYaml .Values.resources | nindent 10 }}
        securityContext:
          allowPrivilegeEscalation: false
          readOnlyRootFilesystem: true
          capabilities:
            drop:
              - ALL
        probes:
          # Holds liveness and readiness off until bootstrap completes: /ready is
          # 503 until then. 30 x 5 s = 150 s.
          startup:
            enabled: true
            custom: true
            spec:
              httpGet:
                path: /ready
                port: 8080
              periodSeconds: 5
              failureThreshold: 30
          # No dependency, no I/O: never point liveness at /ready.
          liveness:
            enabled: true
            custom: true
            spec:
              httpGet:
                path: /health
                port: 8080
              periodSeconds: 10
              timeoutSeconds: 5
              failureThreshold: 6
          readiness:
            enabled: true
            custom: true
            spec:
              httpGet:
                path: /ready
                port: 8080
              periodSeconds: 5
              failureThreshold: 2
{{- end -}}
