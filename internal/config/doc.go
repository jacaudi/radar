// Package config reads the service's runtime configuration from environment
// values and validates it at startup. Parsing follows the Python service's
// config.py and style.py rule for rule: a variable that is unset takes its
// default, one that is set but blank is an error, and every error names the
// variable. The package takes its values through a lookup function and imports
// no configuration library; cmd/radar supplies the lookup.
package config
