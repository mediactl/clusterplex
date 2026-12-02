package clustarrobj

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/mediactl/clusterplex/pkg/plexseed"
)

// seedFile is a MediaFile as the JSON tables hold it (contract false) --
// with fields the contract does not carry and empty lists -- or as
// library_v1 gives it (contract true): only the contract's fields, and no
// empty list.
func seedFile(contract bool) *unstructured.Unstructured {
	mediaInfo := map[string]any{
		"container": "matroska", "videoCodec": "hevc", "videoProfile": "Main 10", "pixelFormat": "yuv420p10le",
		"videoBitDepth": int64(10), "width": int64(3840), "height": int64(2160), "fpsMilli": int64(23976),
		"videoBitrateKbps": int64(18000), "runtimeMillis": int64(7_200_000), "hdr": "HDR10",
		"audio": []any{
			map[string]any{"index": int64(1), "codec": "eac3", "language": "en", "channels": int64(6), "channelLayout": "5.1(side)", "bitrateKbps": int64(640), "default": true},
			map[string]any{"index": int64(2), "codec": "aac", "language": "en", "title": "Commentary", "channels": int64(2), "commentary": true},
		},
		"subtitles": []any{map[string]any{"index": int64(3), "codec": "subrip", "language": "en", "forced": true}},
	}
	status := map[string]any{
		"probeHash": "p1", "mediaInfo": mediaInfo,
		"markers": map[string]any{"result": "Found", "segments": []any{
			map[string]any{"kind": "intro", "startMs": int64(1000), "endMs": int64(61000), "source": "detected", "confidence": int64(90)},
		}, "analysis": map[string]any{"result": "Done"}},
	}
	if contract {
		status["sidecars"] = nil
		delete(status, "sidecars")
	} else {
		mediaInfo["doviProfile"] = int64(8)
		mediaInfo["chapters"] = int64(12)
		mediaInfo["audio"].([]any)[0].(map[string]any)["sampleRateHz"] = int64(48000)
		status["markers"].(map[string]any)["fetchedAt"] = "2026-11-01T00:00:00Z"
		status["sidecars"] = []any{}
		status["graftTag"] = "g1"
	}
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "catalog.clustarr.io/v1alpha1", "kind": "MediaFile",
		"metadata": map[string]any{"name": "f", "namespace": "media", "uid": "0b7f6a2e-8f4c-4d1e-9a57-2c1d3e4f5a6b"},
		"spec": map[string]any{"path": "/data/movies/Heat (1995)/Heat.mkv", "sizeBytes": int64(42_000_000_000),
			"mediaRef": map[string]any{"kind": "movie", "name": "heat"}},
		"status": status,
	}}
	if contract {
		u.SetAnnotations(map[string]string{ContractAnnotation: ContractV1})
	}
	return u
}

// TestTheV2SeedKeyIsPinned: the v2 key's encoding is a contract with the
// keys stamped on Plex's rows: a change to it re-seeds every file.
func TestTheV2SeedKeyIsPinned(t *testing.T) {
	o := Of(seedFile(true))
	require.Contains(t, o.SeedKey, "v2:")
	assert.Equal(t, "v2:3b9e4726db2c813f0eef4ad712fba8840613ca94e750ab14e7c9003d2fa3b210", o.SeedKey)
}

// TestTheV2SeedKeyIsTheSameFromEitherStore: a file read from the JSON
// tables, with fields the seeder does not read and empty lists, has the
// v2 key of the same file read through library_v1 -- what the cutover's
// bridge stamps -- while its old key is another.
func TestTheV2SeedKeyIsTheSameFromEitherStore(t *testing.T) {
	fromJSON, fromContract := Of(seedFile(false)), Of(seedFile(true))
	assert.Equal(t, SeedKeyV2(fromJSON), fromContract.SeedKey)
	assert.NotContains(t, fromJSON.SeedKey, "v2:", "a JSON read keeps today's key")
	// A change the seeder writes moves the key; one it does not, does not.
	moved := seedFile(true)
	moved.Object["status"].(map[string]any)["probeHash"] = "p2"
	assert.NotEqual(t, fromContract.SeedKey, Of(moved).SeedKey)
}

// TestTheV2SeedKeyCarriesEveryFieldTheSeederReads: the v2 key names the
// seeder's fields by hand, and library_v1 carries them by hand: a field
// plexseed's mirror types gain fails here until the encoder (SeedKeyV2) and
// clustarr's contract (its v1.sql) both carry it -- else a file whose new
// field changes is never seeded again.
func TestTheV2SeedKeyCarriesEveryFieldTheSeederReads(t *testing.T) {
	encoded := map[reflect.Type][]string{
		reflect.TypeOf(plexseed.Input{}): {"Path", "SizeBytes", "ProbeHash", "Probe", "Markers", "Sidecars",
			// not the file's: the item's language and the file's own boxes
			"OriginalLanguage", "FastStart"},
		reflect.TypeOf(plexseed.Probe{}): {"Container", "VideoCodec", "VideoProfile", "PixelFormat", "VideoBitDepth", "Width",
			"Height", "FpsMilli", "VideoBitrateKbps", "RuntimeMillis", "Audio", "Subtitles", "HDR"},
		reflect.TypeOf(plexseed.Audio{}):    {"Index", "Codec", "Profile", "Language", "Title", "Channels", "ChannelLayout", "BitrateKbps", "Default", "Commentary"},
		reflect.TypeOf(plexseed.Subtitle{}): {"Index", "Codec", "Language", "Title", "Forced", "HearingImpaired", "Bitmap"},
		reflect.TypeOf(plexseed.Markers{}):  {"Result", "Segments", "Analysis"},
		reflect.TypeOf(plexseed.Segment{}):  {"Kind", "StartMs", "EndMs", "Source", "Confidence"},
		reflect.TypeOf(plexseed.Analysis{}): {"Result"},
		reflect.TypeOf(plexseed.Sidecar{}):  {"Name", "Language", "Forced", "HI"},
	}
	for typ, want := range encoded {
		var got []string
		for i := range typ.NumField() {
			if f := typ.Field(i); f.IsExported() {
				got = append(got, f.Name)
			}
		}
		assert.ElementsMatch(t, want, got, "%s: a field the v2 key and library_v1 do not carry", typ.Name())
	}
}
