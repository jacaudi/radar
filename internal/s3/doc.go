// Package s3 is an anonymous, stdlib-only client for the public NOAA NEXRAD
// buckets: ListObjectsV2 with continuation, a one-key Probe and GetObject. It
// signs nothing and imports no AWS SDK. Requests run through httpretry with an
// S3 retry table (3 attempts for 500, 502, 503, 504 and network errors).
//
// A failure is a *scan.Error with code Internal whose Detail names neither the
// bucket nor the key; the S3 <Code> and HTTP status travel on the
// *ResponseError in its Err, for cmd/radar to log. This package logs nothing.
package s3
