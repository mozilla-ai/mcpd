package context

import (
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// writeContextFile writes the given execution context content to a new file and returns its path.
func writeContextFile(t *testing.T, content string) string {
	t.Helper()

	// NOTE: The execution context refuses to save into a directory other users can read.
	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0o700))

	path := filepath.Join(dir, "secrets.toml")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	return path
}

// writeReferenceContext writes an execution context whose every value is a variable reference, and
// returns its path.
func writeReferenceContext(t *testing.T) string {
	t.Helper()

	return writeContextFile(t, `[servers.github]
args = ["--token=${REFERENCED_VALUE}"]

[servers.github.env]
TOKEN = "${REFERENCED_VALUE}"

[servers.github.volumes]
workspace = "${REFERENCED_VALUE}"
`)
}

// TestNewExportedContext_SavesTheValuesAsGiven pins that an exported context writes the references it
// was given, including where this process happens to be able to resolve them.
func TestNewExportedContext_SavesTheValuesAsGiven(t *testing.T) {
	t.Setenv("REFERENCED_VALUE", "resolved")

	path := filepath.Join(t.TempDir(), "exported.toml")

	cfg := NewExecutionContextConfig(path)
	cfg.Servers["github"] = NewExportedContext(
		"github",
		[]string{"--token=${REFERENCED_VALUE}"},
		map[string]string{"TOKEN": "${REFERENCED_VALUE}"},
	)

	require.NoError(t, cfg.SaveExportedConfig())

	saved, err := os.ReadFile(path)
	require.NoError(t, err)

	require.Contains(t, string(saved), "${REFERENCED_VALUE}")
	require.NotContains(t, string(saved), "resolved")
}

// TestSaveConfig_LeavesNoTemporaryFileBehind pins that a save does not leave the file it encoded beside
// the stored one. That file holds every configured server's values, so a copy of it left in the directory
// holds them too.
func TestSaveConfig_LeavesNoTemporaryFileBehind(t *testing.T) {
	t.Parallel()

	path := writeContextFile(t, `[servers.github.env]
TOKEN = "kept"
`)

	cfg, err := (&DefaultLoader{}).Load(path)
	require.NoError(t, err)

	srv, ok := cfg.Get("github")
	require.True(t, ok)

	res, err := cfg.Upsert(srv.WithEnv(map[string]string{"TOKEN": "changed"}))
	require.NoError(t, err)
	require.Equal(t, Updated, res)

	entries, err := os.ReadDir(filepath.Dir(path))
	require.NoError(t, err)

	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}

	require.Equal(t, []string{filepath.Base(path)}, names, "the stored file is the only one left")
}

// TestUpsert_KeepsAReferenceAnotherServerHolds pins that writing one server leaves a second server's
// references as the file holds them, because a save serializes every entry rather than the one changed.
func TestUpsert_KeepsAReferenceAnotherServerHolds(t *testing.T) {
	t.Setenv("GITHUB_REFERENCE", "github-resolved")
	t.Setenv("FILESYSTEM_REFERENCE", "filesystem-resolved")

	path := writeContextFile(t, `[servers.github.env]
TOKEN = "${GITHUB_REFERENCE}"

[servers.filesystem.env]
TOKEN = "${FILESYSTEM_REFERENCE}"
`)

	cfg, err := (&DefaultLoader{}).Load(path)
	require.NoError(t, err)

	srv, ok := cfg.Get("github")
	require.True(t, ok)

	working := maps.Clone(srv.RawEnv)
	working["UNRELATED"] = "1"

	res, err := cfg.Upsert(srv.WithEnv(working))
	require.NoError(t, err)
	require.Equal(t, Updated, res)

	saved, err := os.ReadFile(path)
	require.NoError(t, err)

	require.Contains(t, string(saved), "UNRELATED", "the change reaches the file")
	require.Contains(t, string(saved), "${FILESYSTEM_REFERENCE}", "the untouched server keeps its reference")
	require.NotContains(t, string(saved), "filesystem-resolved")
	require.NotContains(t, string(saved), "github-resolved")
}

// TestUpsert_KeepsAReferenceTheFileHolds pins that a write leaves the entry's own untouched values as the
// file holds them, rather than saving the form the loader resolved for the caller to read.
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

	res, err := cfg.Upsert(srv.WithEnv(working))
	require.NoError(t, err)
	require.Equal(t, Updated, res)

	saved, err := os.ReadFile(path)
	require.NoError(t, err)

	require.Contains(t, string(saved), "UNRELATED", "the change reaches the file")
	require.Contains(t, string(saved), "${REFERENCED_VALUE}")
	require.NotContains(t, string(saved), "resolved")
}
