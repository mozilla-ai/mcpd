package context

import (
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mozilla-ai/mcpd/internal/perms"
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

// TestSaveConfig_KeepsAModeTheOperatorTightened pins that a save does not widen access to the file it
// replaces. The replacement carries the mode the save path asks for, which would otherwise undo a
// restriction the operator put on the stored file.
func TestSaveConfig_KeepsAModeTheOperatorTightened(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0o700))

	path := filepath.Join(dir, "exported.toml")
	require.NoError(t, os.WriteFile(path, []byte("\n"), 0o600))

	cfg := NewExecutionContextConfig(path)
	cfg.Servers["github"] = NewExportedContext("github", nil, map[string]string{"TOKEN": "kept"})

	require.NoError(t, cfg.SaveExportedConfig())

	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm(), "the mode the stored file held is kept")
}

// TestSaveConfig_ReplacesTheFileRatherThanRewritingIt pins that a save puts a new file in place of the
// stored one. A file rewritten where it stands is empty from the moment it is opened, so a write that
// fails part way through loses the configuration it was replacing.
func TestSaveConfig_ReplacesTheFileRatherThanRewritingIt(t *testing.T) {
	t.Parallel()

	path := writeContextFile(t, `[servers.github.env]
TOKEN = "kept"
`)

	before, err := os.Stat(path)
	require.NoError(t, err)

	cfg, err := (&DefaultLoader{}).Load(path)
	require.NoError(t, err)

	srv, ok := cfg.Get("github")
	require.True(t, ok)

	res, err := cfg.Upsert(srv.WithEnv(map[string]string{"TOKEN": "changed"}))
	require.NoError(t, err)
	require.Equal(t, Updated, res)

	after, err := os.Stat(path)
	require.NoError(t, err)

	require.False(t, os.SameFile(before, after), "the stored file was replaced rather than rewritten")
}

// TestSaveConfig_SetsThePermissionsEachSavePathAsksFor pins the mode of the file a save leaves in place.
// The replacement file is created private to this user, so each save sets the mode it wants rather than
// inheriting one, and an exported context stays readable where a runtime context does not.
func TestSaveConfig_SetsThePermissionsEachSavePathAsksFor(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		save     func(*ExecutionContextConfig) error
		expected os.FileMode
	}{
		{
			name:     "a runtime context is private to this user",
			save:     (*ExecutionContextConfig).SaveConfig,
			expected: perms.SecureFile,
		},
		{
			name:     "an exported context is readable",
			save:     (*ExecutionContextConfig).SaveExportedConfig,
			expected: perms.RegularFile,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			require.NoError(t, os.Chmod(dir, 0o700))

			cfg := NewExecutionContextConfig(filepath.Join(dir, "secrets.toml"))
			cfg.Servers["github"] = NewExportedContext("github", nil, map[string]string{"TOKEN": "kept"})

			require.NoError(t, tc.save(cfg))

			info, err := os.Stat(cfg.filePath)
			require.NoError(t, err)
			require.Equal(t, tc.expected, info.Mode().Perm())
		})
	}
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

// TestUpsert_LeavesEverythingAsFoundWhenTheSaveFails pins that a failed save reports Noop truthfully:
// the stored file still holds what it held, and the entry in memory still matches it.
func TestUpsert_LeavesEverythingAsFoundWhenTheSaveFails(t *testing.T) {
	t.Parallel()

	path := writeContextFile(t, `[servers.github.env]
TOKEN = "kept"
`)
	dir := filepath.Dir(path)

	cfg, err := (&DefaultLoader{}).Load(path)
	require.NoError(t, err)

	srv, ok := cfg.Get("github")
	require.True(t, ok)

	// A directory that cannot be written to is the cheapest save failure to arrange, because the
	// replacement file cannot be created in it.
	require.NoError(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() {
		_ = os.Chmod(dir, 0o700)
	})

	res, err := cfg.Upsert(srv.WithEnv(map[string]string{"TOKEN": "changed"}))
	require.Error(t, err)
	require.Equal(t, Noop, res)

	held, ok := cfg.Get("github")
	require.True(t, ok)
	require.Equal(t, map[string]string{"TOKEN": "kept"}, held.RawEnv, "the entry in memory is as it was found")

	require.NoError(t, os.Chmod(dir, 0o700))

	saved, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Contains(t, string(saved), `TOKEN = "kept"`, "the stored file is as it was found")
	require.NotContains(t, string(saved), "changed")
}
