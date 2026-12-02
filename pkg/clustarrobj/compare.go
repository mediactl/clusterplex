package clustarrobj

import (
	"reflect"
)

// Differences are the fields at which two Objects of one file or item
// differ as cluster-plex reads them -- a read from clustarr's JSON tables
// and one through library_v1, at the cutover: every field after Of(), the
// probe, markers and sidecars as the seeder decodes them (SeedInput), and
// the seed keys compared in their v2 form. None is the cutover's bar.
func Differences(fromJSON, fromContract *Object) []string {
	var out []string
	if fromJSON.Kind == "MediaFile" {
		if SeedKeyV2(fromJSON) != SeedKeyV2(fromContract) {
			out = append(out, "SeedKey")
		}
		a, aok := fromJSON.SeedInput()
		b, bok := fromContract.SeedInput()
		if aok != bok || !reflect.DeepEqual(a, b) {
			out = append(out, "SeedInput")
		}
	}
	x, y := *fromJSON, *fromContract
	for _, o := range []*Object{&x, &y} {
		o.SeedKey, o.Probe, o.Markers, o.Sidecars = "", nil, nil, nil
	}
	xv, yv := reflect.ValueOf(x), reflect.ValueOf(y)
	for i := range xv.NumField() {
		if !reflect.DeepEqual(xv.Field(i).Interface(), yv.Field(i).Interface()) {
			out = append(out, xv.Type().Field(i).Name)
		}
	}
	return out
}
