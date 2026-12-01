// Package pipeline turns one scan request into one rendered payload: it
// resolves the site, source and renderer, validates the request, discovers
// the newest scan (TTL-cached and single-flighted), looks the result up in the
// payload cache and, on a miss, admits it to the render queue, downloads,
// decodes, clips, masks and renders it. It also exposes the narrow surface the
// pre-render poller needs: uncached discovery, cache status and the published
// scan of each watched target. The behaviour is the Python service's
// service.py; the package has no HTTP in it and imports no renderer.
package pipeline
