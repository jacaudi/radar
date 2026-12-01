# Deploying radar

This task guide deploys the radar container with Docker Compose, with radar's
own Helm chart, or with the bjw-s `app-template` chart. For the container
itself (build, every environment variable, probes, metrics) see
[Running the radar container](running-the-container.md); this page only wires
it into a deployment.

## What Every Deployment Needs

radar is one stateless container, `ghcr.io/jacaudi/radar`, a static binary on
a distroless `nonroot` base. Whatever runs it should do these things:

- **Publish the API port, keep the metrics port private.** The API is on
  `PORT` (8080); `/metrics` is on `ADMIN_PORT` (9090) only. Give 9090 to your
  scraper and keep it off any ingress or public interface.
- **Put per-client rate limits at the ingress.** radar sheds load by queue
  admission only; it does not limit clients.
- **Probe `/health` for liveness and `/ready` for readiness.** `/ready` is
  `503` until bootstrap completes and again while the service drains. Never
  restart on `/ready`: it reports not-ready under sustained queue saturation
  by design.
- **Set a grace period above the drain.** On `SIGTERM` radar waits
  `SHUTDOWN_DRAIN_SECONDS` (5), then lets in-flight renders finish for up to
  `SHUTDOWN_TIMEOUT_SECONDS` (20). Use 60 s.
- **Single replica: set `READY_FAIL_ON_QUEUE_FULL=false`.** There is no
  sibling to shed to. Leave it at its default with two or more replicas.
- **Size memory above the worst case.** The service logs it at startup as
  `worst_case_resident_mb`: `CACHE_MAX_BYTES` plus 250 MB per render worker,
  about 1.3 GB at the defaults on four CPUs. The Go runtime sets `GOMEMLIMIT`
  to 85% of the container limit.
- **Mount nothing.** The basemap and fonts are embedded and the service writes
  no files, so a read-only root filesystem works.

Every setting is an environment variable; see
[Configuration](running-the-container.md#3-configuration) for the full list.
To keep the first scans fast, set `PREWARM_TARGETS`, for example
`KATX:l2:png,TLX:l3:geojson`.

## Docker Compose

Save as `compose.yaml` and run `docker compose up -d`:

```yaml
services:
  radar:
    image: ghcr.io/jacaudi/radar:v0.1.0   # pin a release tag, never :latest
    restart: unless-stopped
    ports:
      - "8080:8080"              # the API: put your rate-limiting proxy in front of it
      - "127.0.0.1:9090:9090"    # /metrics: loopback only, for a local scraper
    environment:
      READY_FAIL_ON_QUEUE_FULL: "false"   # single replica: no sibling to shed to
      # PREWARM_TARGETS: "KATX:l2:png,TLX:l3:geojson"
      # LOG_LEVEL: INFO
    read_only: true
    cap_drop:
      - ALL
    security_opt:
      - no-new-privileges:true
    stop_grace_period: 60s       # above SHUTDOWN_DRAIN_SECONDS + SHUTDOWN_TIMEOUT_SECONDS
    mem_limit: 2g                # above worst_case_resident_mb (see above)
    healthcheck:
      # The image has no shell or curl; the binary probes /health itself.
      test: ["CMD", "/radar", "healthcheck"]
      interval: 30s
      timeout: 5s
      start_period: 15s
      retries: 3
```

The healthcheck probes `/health`, the liveness endpoint. Do not point a
Compose healthcheck or restart policy at `/ready`.

Check it:

```bash
docker compose ps                     # radar ... (healthy)
curl -s http://localhost:8080/ready   # 503 until bootstrap completes, then 200
```

## Helm Chart

radar's chart is built on the bjw-s [common](https://github.com/bjw-s-labs/helm-charts/tree/main/charts/library/common)
library chart and published as an OCI artifact next to each release:

```text
oci://ghcr.io/jacaudi/charts/radar
```

Install a release (the chart version equals the app version, and its default
image tag is `v<version>`):

```bash
helm install radar oci://ghcr.io/jacaudi/charts/radar \
  --version 0.1.0 \
  --namespace radar --create-namespace
```

The defaults are one replica, a non-root read-only container with every
capability dropped, startup and readiness probes on `/ready`, a liveness probe
on `/health`, a 60 s grace period, and `READY_FAIL_ON_QUEUE_FULL=false`. Override
them with `--set` or `-f values.yaml`:

| Value | Default | What it does |
|---|---|---|
| `image.tag` | `v<appVersion>` | image tag |
| `controller.replicas` | `1` | replica count; with 2+, also unset `env.READY_FAIL_ON_QUEUE_FULL` |
| `env` | `READY_FAIL_ON_QUEUE_FULL: "false"` | radar's environment variables, as a map; quote every value |
| `envFrom` | `[]` | ConfigMap or Secret references for environment variables |
| `resources` | 100m CPU, 512Mi request, 2Gi memory limit | requests and limits |
| `terminationGracePeriodSeconds` | `60` | keep above the drain and shutdown timeouts |
| `service.port`, `service.metricsPort` | `8080`, `9090` | the two Service ports |
| `ingress.enabled` | `false` | an Ingress for the API port only; add your rate-limit annotations |
| `route.enabled` | `false` | a Gateway API HTTPRoute for the API port only; set `route.parentRefs` and `route.hostnames` |
| `metrics.serviceMonitor.enabled` | `false` | a ServiceMonitor scraping the metrics port |
| `podDisruptionBudget.enabled` | `false` | a PodDisruptionBudget; useful with 2+ replicas |

For example, two replicas that prewarm two sites, scraped by the Prometheus
Operator:

```yaml
controller:
  replicas: 2
env:
  PREWARM_TARGETS: "KATX:l2:png,TLX:l3:geojson"
metrics:
  serviceMonitor:
    enabled: true
podDisruptionBudget:
  enabled: true
```

To expose the API through a Gateway API gateway instead of an Ingress, attach
an HTTPRoute to your Gateway. The backend is always the API port; the metrics
port is never routed:

```yaml
route:
  enabled: true
  parentRefs:
    - name: gateway
      namespace: gateway-system
      sectionName: https
  hostnames:
    - radar.example.com
  # rules:                     # optional; default is one rule matching PathPrefix /
  #   - matches:
  #       - path: {type: PathPrefix, value: /v1}
  #     timeouts:
  #       request: 30s
```

Every value is documented in [`chart/values.yaml`](../chart/values.yaml).

## bjw-s App-Template

If you already deploy everything with the bjw-s
[app-template](https://github.com/bjw-s-labs/helm-charts/tree/main/charts/other/app-template)
chart, run radar from it instead. Save as `values.yaml`:

```yaml
controllers:
  radar:
    replicas: 1
    strategy: RollingUpdate

    containers:
      app:
        image:
          repository: ghcr.io/jacaudi/radar
          tag: v0.1.0
        env:
          READY_FAIL_ON_QUEUE_FULL: "false"   # single replica: no sibling to shed to
          # PREWARM_TARGETS: "KATX:l2:png,TLX:l3:geojson"
        probes:
          startup:
            enabled: true
            custom: true
            spec:
              httpGet: { path: /ready, port: 8080 }
              periodSeconds: 5
              failureThreshold: 30
          liveness:
            enabled: true
            custom: true
            spec:
              httpGet: { path: /health, port: 8080 }
              periodSeconds: 10
              timeoutSeconds: 5
              failureThreshold: 6
          readiness:
            enabled: true
            custom: true
            spec:
              httpGet: { path: /ready, port: 8080 }
              periodSeconds: 5
              failureThreshold: 2
        resources:
          requests: { cpu: 100m, memory: 512Mi }
          limits: { memory: 2Gi }
        securityContext:
          allowPrivilegeEscalation: false
          readOnlyRootFilesystem: true
          capabilities:
            drop: ["ALL"]

defaultPodOptions:
  automountServiceAccountToken: false
  terminationGracePeriodSeconds: 60   # above the drain + shutdown timeouts
  securityContext:
    runAsNonRoot: true
    runAsUser: 65532       # the image's distroless nonroot user
    runAsGroup: 65532
    seccompProfile:
      type: RuntimeDefault

service:
  app:
    controller: radar
    ports:
      http:
        port: 8080
      metrics:
        port: 9090

serviceMonitor:
  app:
    service:
      identifier: app
    endpoints:
      - port: metrics
        scheme: http
        path: /metrics
        interval: 30s
        scrapeTimeout: 10s

ingress:
  app:
    className: nginx          # your ingress class; add your per-client rate-limit annotations
    hosts:
      - host: radar.example.com
        paths:
          - path: /
            pathType: Prefix
            service:
              identifier: app
              port: http      # the API port only: never route `metrics`

route:                        # Gateway API, instead of (or beside) `ingress`
  app:
    parentRefs:
      - name: gateway
        namespace: gateway-system
        sectionName: https
    hostnames:
      - radar.example.com
    rules:
      - backendRefs:
          - identifier: app
            port: http        # the API port only: never route `metrics`
```

```bash
helm upgrade --install radar oci://ghcr.io/bjw-s-labs/helm/app-template \
  --version 5.3.0 \
  -f values.yaml --namespace radar --create-namespace
```

The same `values.yaml` is the `spec.values` block of a Flux `HelmRelease`.
Drop the `serviceMonitor` block if you do not run the Prometheus Operator, and
whichever of the `ingress` and `route` blocks you do not use. Put your
per-client rate limits in front of `/v1/scan` either way.

[← Back to README](../README.md)
