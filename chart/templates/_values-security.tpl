{{/*
Build defaultPodOptions structure from flat values
*/}}
{{- define "radar.values.security" -}}
defaultPodOptions:
  # radar never talks to the Kubernetes API.
  automountServiceAccountToken: false
  enableServiceLinks: false
  hostIPC: false
  hostNetwork: false
  hostPID: false
  # SIGTERM -> not ready -> SHUTDOWN_DRAIN_SECONDS -> in-flight renders get up to
  # SHUTDOWN_TIMEOUT_SECONDS. Keep this above their sum.
  terminationGracePeriodSeconds: {{ .Values.terminationGracePeriodSeconds }}
  securityContext:
    runAsNonRoot: true
    runAsUser: 65532
    runAsGroup: 65532
    seccompProfile:
      type: RuntimeDefault
{{- end -}}
