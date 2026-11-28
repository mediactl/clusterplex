package plexposters

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSmall(t *testing.T) {
	for _, tc := range []struct {
		name  string
		width int
		rules []Rule
		want  bool
	}{
		{"the phone's box under the rule", 360, []Rule{{MaxWidth: 450}}, true},
		{"at the rule", 450, []Rule{{MaxWidth: 450}}, true},
		{"one over", 451, []Rule{{MaxWidth: 450}}, false},
		{"no width asked", 0, []Rule{{MaxWidth: 450}}, false},
		{"no rules", 360, nil, false},
		{"any rule is enough", 360, []Rule{{MaxWidth: 200}, {MaxWidth: 450}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, Small(Request{Width: tc.width}, tc.rules))
		})
	}
}
