// Package level3 finds and decodes NEXRAD Level III (NIDS) base-reflectivity
// products, N0B and N0Q, from the real-time Level III bucket.
//
// Keys are flat, SSS_PPP_YYYY_MM_DD_HH_MM_SS, with no reverse-listing API, so
// discovery lists yesterday's and today's UTC date prefixes and ranks the
// keys, which sort chronologically. A request for N0B never falls back to
// N0Q: Ref.RequestedProduct always equals Ref.Product. This package logs
// nothing.
package level3
