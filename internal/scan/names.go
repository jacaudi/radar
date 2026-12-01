package scan

// Source names: the wire contract of the source query parameter, the keys of
// the pipeline's source map and the values of PREWARM_TARGETS and
// READY_REQUIRE_SOURCES.
const (
	SourceL2 = "l2"
	SourceL3 = "l3"
)

// Format names: the wire contract of the format query parameter, the keys of
// the pipeline's renderer map and each renderer's Name.
const (
	FormatPNG     = "png"
	FormatGeoJSON = "geojson"
)

// Values of Ref.Fallback, set by the Level II source's discovery when it listed
// every slot instead of trusting its sampled search.
const (
	FallbackRotation = "rotation" // the sampled search could not trust the ring
	FallbackStale    = "stale"    // the sampled answer was too old to trust
)
