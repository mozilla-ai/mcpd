//go:build unix

package context

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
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
