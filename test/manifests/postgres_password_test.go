package manifests_test

import (
	"path"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A variable from a Secret is what the Secret held when the container
// started. A role whose password is rotated would lock the manager and Plex
// out at their next connection, for as long as the pod runs, so each install
// also mounts the key as a file, which the kubelet rewrites, and tells the
// manager where it is: the manager reads it for every connection it opens
// and hands the path to the shim (PLEX_PG_PASSWORD_FILE). The file must be
// the variable's own Secret and key, in a mount of the whole directory: a
// subPath mount is never rewritten.
func TestThePlexPodsDatabasePasswordIsAlsoAFileTheKubeletRewrites(t *testing.T) {
	base, chart := installs(t)
	for _, in := range []install{base, chart} {
		t.Run(in.name, func(t *testing.T) {
			ref := get(in.env()["CLUSTERPLEX_POSTGRES_PASSWORD"], "valueFrom", "secretKeyRef")
			require.NotNil(t, ref, "the password comes from a Secret")
			file := in.envValue("CLUSTERPLEX_POSTGRES_PASSWORD_FILE")
			require.NotEmpty(t, file, "the manager is told where the password's file is")

			var volume string
			for _, m := range list(in.plex, "volumeMounts") {
				if str(m, "mountPath") != path.Dir(file) {
					continue
				}
				assert.Empty(t, str(m, "subPath"), "a subPath mount is not rewritten when the Secret changes")
				assert.Equal(t, true, get(m, "readOnly"))
				volume = str(m, "name")
			}
			require.NotEmpty(t, volume, "nothing is mounted at %s", path.Dir(file))

			var found bool
			for _, v := range list(in.sts, "spec", "template", "spec", "volumes") {
				if str(v, "name") != volume {
					continue
				}
				found = true
				assert.Equal(t, str(ref, "name"), str(v, "secret", "secretName"), "the file is the variable's Secret")
				items := list(v, "secret", "items")
				require.Len(t, items, 1)
				assert.Equal(t, str(ref, "key"), str(items[0], "key"), "and its key")
				assert.Equal(t, path.Base(file), str(items[0], "path"))
				assert.NotEqual(t, true, get(v, "secret", "optional"), "the pod waits for its database's Secret")
			}
			assert.True(t, found, "the mount %s has no volume", volume)
		})
	}
}
