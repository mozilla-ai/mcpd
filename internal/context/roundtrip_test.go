package context

import (
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// writeReferenceContext writes an execution context whose every value is a variable reference, and
// returns its path.
func writeReferenceContext(t *testing.T) string {
	t.Helper()

	// NOTE: The execution context refuses to save into a directory other users can read.
	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0o700))

	path := filepath.Join(dir, "secrets.toml")
	content := `[servers.github]
args = ["--token=${REFERENCED_VALUE}"]

[servers.github.env]
TOKEN = "${REFERENCED_VALUE}"

[servers.github.volumes]
workspace = "${REFERENCED_VALUE}"
`
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	return path
}

func TestUpsert_KeepsAReferenceTheFileHolds(t *testing.T) {
	t.Setenv("REFERENCED_VALUE", "resolved")

	path := writeReferenceContext(t)

	cfg, err := (&DefaultLoader{}).Load(path)
	require.NoError(t, err)

	srv, ok := cfg.Get("github")
	require.True(t, ok)
	require.Equal(t, "resolved", srv.Env()["TOKEN"], "the loader resolves a reference for the caller")

	working := maps.Clone(srv.RawEnv)
	working["UNRELATED"] = "1"

	_, err = cfg.Upsert(srv.WithEnv(working))
	require.NoError(t, err)

	saved, err := os.ReadFile(path)
	require.NoError(t, err)

	// NOTE: Asserting the reference is held is what fails if a resolved value reaches the file, so this
	// test states no separate precondition.
	require.Contains(t, string(saved), "${REFERENCED_VALUE}")
	require.NotContains(t, string(saved), "resolved")
}
