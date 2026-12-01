//go:build unix

package context

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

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
