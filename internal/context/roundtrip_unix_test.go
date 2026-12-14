//go:build unix

package context

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mozilla-ai/mcpd/internal/perms"
)

// skipIfPrivileged skips the test where the process can ignore file permissions, because a test that
// arranges a failure by removing permissions cannot see one.
func skipIfPrivileged(t *testing.T) {
	t.Helper()

	if os.Geteuid() == 0 {
		t.Skip("a privileged process ignores the permissions this test removes")
	}
}

// TestSaveConfig_ReportsAPathItCannotResolve pins that a save fails rather than replacing a symlink whose
// file it cannot reach. Replacing the link would leave that file holding the configuration it held
// before, with every later read taking the new location.
func TestSaveConfig_ReportsAPathItCannotResolve(t *testing.T) {
	t.Parallel()
	skipIfPrivileged(t)

	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0o700))

	stored := filepath.Join(dir, "stored")
	require.NoError(t, os.Mkdir(stored, 0o700))

	target := filepath.Join(stored, "real.toml")
	link := filepath.Join(dir, "secrets.toml")

	require.NoError(t, os.WriteFile(target, []byte("[servers.github.env]\nTOKEN = \"kept\"\n"), 0o600))
	require.NoError(t, os.Symlink(target, link))

	cfg, err := (&DefaultLoader{}).Load(link)
	require.NoError(t, err)

	srv, ok := cfg.Get("github")
	require.True(t, ok)

	// A directory that cannot be searched is the cheapest way to arrange a path that cannot be resolved.
	require.NoError(t, os.Chmod(stored, 0o000))
	t.Cleanup(func() {
		// A directory left unsearchable cannot be removed, so a failure here is reported rather than
		// left to surface as a failure to remove the temporary directory.
		if err := os.Chmod(stored, 0o700); err != nil {
			t.Errorf("could not restore the permissions on '%s': %v", stored, err)
		}
	})

	res, err := cfg.Upsert(srv.WithEnv(map[string]string{"TOKEN": "changed"}))
	require.Error(t, err)
	require.Equal(t, Noop, res)

	info, err := os.Lstat(link)
	require.NoError(t, err)
	require.NotZero(t, info.Mode()&os.ModeSymlink, "the stored path is still a symlink")

	require.NoError(t, os.Chmod(stored, 0o700))

	saved, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Contains(t, string(saved), `TOKEN = "kept"`, "the stored file is as it was found")
}

// TestSaveConfig_WritesThroughASymlink pins that a stored path which is a symlink stays one and that the
// change reaches the file it names. Replacing the link instead would leave that file holding the
// configuration it held before, with nothing saying so and every later read taking the new location.
func TestSaveConfig_WritesThroughASymlink(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0o700))

	target := filepath.Join(dir, "real.toml")
	link := filepath.Join(dir, "secrets.toml")

	content := `[servers.github.env]
TOKEN = "kept"
`
	require.NoError(t, os.WriteFile(target, []byte(content), 0o600))
	require.NoError(t, os.Symlink(target, link))

	cfg, err := (&DefaultLoader{}).Load(link)
	require.NoError(t, err)

	srv, ok := cfg.Get("github")
	require.True(t, ok)

	res, err := cfg.Upsert(srv.WithEnv(map[string]string{"TOKEN": "changed"}))
	require.NoError(t, err)
	require.Equal(t, Updated, res)

	info, err := os.Lstat(link)
	require.NoError(t, err)
	require.NotZero(t, info.Mode()&os.ModeSymlink, "the stored path is still a symlink")

	saved, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Contains(t, string(saved), "changed", "the change reaches the file the symlink names")
}

// TestSaveConfig_WritesThroughASymlinkToAFileNotThereYet pins that a stored path which is a symlink to a
// file that has not been created stays a symlink, and that the save creates the file it names. Replacing
// the link would store the configuration where no later read takes.
func TestSaveConfig_WritesThroughASymlinkToAFileNotThereYet(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0o700))

	target := filepath.Join(dir, "real.toml")
	link := filepath.Join(dir, "secrets.toml")

	require.NoError(t, os.Symlink(target, link))

	cfg, err := (&DefaultLoader{}).Load(link)
	require.NoError(t, err)

	res, err := cfg.Upsert(NewExportedContext("github", nil, map[string]string{"TOKEN": "stored"}))
	require.NoError(t, err)
	require.Equal(t, Created, res)

	info, err := os.Lstat(link)
	require.NoError(t, err)
	require.NotZero(t, info.Mode()&os.ModeSymlink, "the stored path is still a symlink")

	saved, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Contains(t, string(saved), "stored", "the configuration reaches the file the symlink names")
}

// TestUpsert_LeavesEverythingAsFoundWhenTheSaveFails pins that a failed save reports Noop truthfully:
// the stored file still holds what it held, and the entry in memory still matches it.
func TestUpsert_LeavesEverythingAsFoundWhenTheSaveFails(t *testing.T) {
	t.Parallel()
	skipIfPrivileged(t)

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
		// A directory left read-only cannot be removed, so a failure here is reported rather than left
		// to surface as a failure to remove the temporary directory.
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Errorf("could not restore the permissions on '%s': %v", dir, err)
		}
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
// NOTE: Unix captures a file's identity when the stat is taken, so a stat held across the
// replacement still names the file it found.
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
