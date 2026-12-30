package platform_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	plexplatform "github.com/mediactl/clusterplex/pkg/plex/platform"
)

func TestLabelIsBounded(t *testing.T) {
	for _, tc := range []struct{ said, want string }{
		{"", "none"},
		{"iOS", "iOS"},
		{"ios", "iOS"},
		{"TVOS", "tvOS"},
		{"Microsoft Edge", "Microsoft Edge"},
		{"a client's own name", "other"},
	} {
		assert.Equal(t, tc.want, plexplatform.Label(tc.said), tc.said)
	}
}
