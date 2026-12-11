package pipeline

import (
	"reflect"
	"slices"
	"testing"

	"github.com/jacaudi/radar/internal/config"
)

// TestConfigSumIsProcessIndependent guards configSum: it prints config.Config
// with %+v, which is the same in every process only while the struct holds
// values. A pointer, map, func, channel or interface would print an address
// or an order, and replicas would hand clients different ETags for one
// payload.
func TestConfigSumIsProcessIndependent(t *testing.T) {
	scalars := []reflect.Kind{
		reflect.Bool, reflect.String, reflect.Float32, reflect.Float64,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
	}
	var walk func(path string, typ reflect.Type)
	walk = func(path string, typ reflect.Type) {
		k := typ.Kind()
		if k == reflect.Struct {
			for f := range typ.Fields() {
				walk(path+"."+f.Name, f.Type)
			}
			return
		}
		if k == reflect.Slice || k == reflect.Array {
			walk(path+"[]", typ.Elem())
			return
		}
		if !slices.Contains(scalars, k) {
			t.Errorf("%s is a %s, which %%+v does not print the same in every process", path, k)
		}
	}
	walk("Config", reflect.TypeFor[config.Config]())
}
