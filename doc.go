// Package radar embeds the WSR-88D site table and exposes lookups over it.
//
// The embed lives here, at the repository root, for two reasons that are not
// independent. sites.json must stay at the root because
// service/pyproject.toml:37-38 force-includes it from there into the Python
// wheel; and //go:embed cannot reach a parent directory ("Patterns may not
// contain '.' or '..'"), so a radarclient/ package cannot embed it. package
// radarclient in radarclient/ imports this package and re-exports NearestSite
// and IsValidSite, so a consumer still imports exactly one package.
package radar
