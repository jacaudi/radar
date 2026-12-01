// Package server is the HTTP surface: the v1 wire contract of the Python
// service on a Huma v2 API over net/http. GET /v1/scan/{site} serves a scan in
// raw or base64 encoding with its metadata envelope, GET /health is liveness,
// GET /ready delegates to the readiness handler, and the OpenAPI spec and docs
// are served at /openapi.json and /docs.
//
// Every failure crosses HTTP as {"error": <code>, "detail": <text>} with one of
// the six codes of package scan. Panics are recovered, reported through the
// error hook and answered as internal without the panic value.
package server
