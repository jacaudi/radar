package catalog_test

import (
	"slices"
	"testing"

	"github.com/jacaudi/radar/internal/source/level2"
	"github.com/jacaudi/radar/internal/source/level3"
	"github.com/jacaudi/radar/radarclient"
)

// The client's product constants are the sources' product lists: no product
// the service serves lacks a constant, and no constant names one it does not.
func TestRadarclientConstantsAreTheServedProducts(t *testing.T) {
	served := map[string][]string{
		"l2": level2.New(nil).Products(),
		"l3": level3.New(nil).Products(),
	}
	client := map[string][]string{
		"l2": {radarclient.ProductBaseReflectivity, radarclient.ProductVelocity, radarclient.ProductCorrelationCoefficient, radarclient.ProductDifferentialReflectivity},
		"l3": {radarclient.ProductN0B, radarclient.ProductN0Q, radarclient.ProductVelocity, radarclient.ProductCorrelationCoefficient, radarclient.ProductDifferentialReflectivity},
	}
	for src, want := range served {
		if got := client[src]; !slices.Equal(got, want) {
			t.Errorf("%s: radarclient constants %v, service products %v", src, got, want)
		}
	}
}
