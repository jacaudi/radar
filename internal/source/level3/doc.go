// Package level3 finds and decodes NEXRAD Level III (NIDS) products from the
// real-time Level III bucket: base reflectivity (N0B, N0Q), and velocity,
// correlation coefficient and differential reflectivity (N0G, N0C, N0X),
// served under their internal/catalog names.
//
// Keys are flat, SSS_PPP_YYYY_MM_DD_HH_MM_SS, with no reverse-listing API, so
// discovery lists yesterday's and today's UTC date prefixes and ranks the
// keys, which sort chronologically. A request for N0B never falls back to
// N0Q. Ref.Product is the key served and Ref.RequestedProduct the name asked
// for: equal for N0B and N0Q, N0G and "velocity" for velocity. This package
// logs nothing.
package level3
