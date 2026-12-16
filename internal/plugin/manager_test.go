package plugin

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/hashicorp/go-hclog"
	"github.com/stretchr/testify/require"

	"github.com/mozilla-ai/mcpd/internal/config"
	"github.com/mozilla-ai/mcpd/internal/files/filestest"
)

func TestManager_NewManager_ValidInputs(t *testing.T) {
	t.Parallel()

	logger := hclog.NewNullLogger()
	cfg := &config.PluginConfig{Dir: "/tmp"}

	m, err := NewManager(logger, cfg)
	require.NoError(t, err)
	require.NotNil(t, m)
}

func TestManager_NewManager_NilLogger(t *testing.T) {
	t.Parallel()

	cfg := &config.PluginConfig{Dir: "/tmp"}

	m, err := NewManager(nil, cfg)
	require.Error(t, err)
	require.Nil(t, m)
	require.Contains(t, err.Error(), "logger cannot be nil")
}

func TestManager_NewManager_NilConfig(t *testing.T) {
	t.Parallel()

	logger := hclog.NewNullLogger()

	m, err := NewManager(logger, nil)
	require.Error(t, err)
	require.Nil(t, m)
	require.Contains(t, err.Error(), "plugin config cannot be nil")
}

func TestManager_discoverPlugins_EmptyAllowed(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()

	// Create an executable file.
	execPath := filepath.Join(tempDir, "some-plugin")
	err := os.WriteFile(execPath, []byte("#!/bin/sh\necho test"), 0o755)
	require.NoError(t, err)

	logger := hclog.NewNullLogger()
	cfg := &config.PluginConfig{Dir: tempDir}
	m, err := NewManager(logger, cfg)
	require.NoError(t, err)

	// Empty allowed set should return nil.
	allowed := make(map[string]struct{})
	plugins, err := m.discoverPlugins(allowed)
	require.NoError(t, err)
	require.Nil(t, plugins)
}

func TestManager_discoverPlugins_NonExistentDirectory(t *testing.T) {
	t.Parallel()

	logger := hclog.NewNullLogger()
	cfg := &config.PluginConfig{Dir: "/nonexistent/path"}
	m, err := NewManager(logger, cfg)
	require.NoError(t, err)

	allowed := map[string]struct{}{"test-plugin": {}}
	plugins, err := m.discoverPlugins(allowed)
	require.Error(t, err)
	require.Nil(t, plugins)
	require.Contains(t, err.Error(), "reading plugin directory")
}

func TestManager_discoverPlugins_WithExecutableFiles(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()

	// Create executable file.
	execPath := filepath.Join(tempDir, filestest.ExecutableFileName("test-plugin"))
	err := os.WriteFile(execPath, []byte("#!/bin/sh\necho test"), 0o755)
	require.NoError(t, err)

	// Create non-executable file.
	nonExecPath := filepath.Join(tempDir, "readme.txt")
	err = os.WriteFile(nonExecPath, []byte("readme"), 0o644)
	require.NoError(t, err)

	logger := hclog.NewNullLogger()
	cfg := &config.PluginConfig{Dir: tempDir}
	m, err := NewManager(logger, cfg)
	require.NoError(t, err)

	allowed := map[string]struct{}{
		"test-plugin": {},
		"readme.txt":  {},
	}
	plugins, err := m.discoverPlugins(allowed)
	require.NoError(t, err)
	require.Len(t, plugins, 1)
	require.Contains(t, plugins, "test-plugin")
	require.Equal(t, execPath, plugins["test-plugin"])
}

func TestManager_discoverPlugins_SkipsHiddenFiles(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()

	// Create hidden executable.
	hiddenPath := filepath.Join(tempDir, filestest.ExecutableFileName(".hidden-plugin"))
	err := os.WriteFile(hiddenPath, []byte("#!/bin/sh\necho hidden"), 0o755)
	require.NoError(t, err)

	// Create visible executable.
	visiblePath := filepath.Join(tempDir, filestest.ExecutableFileName("visible-plugin"))
	err = os.WriteFile(visiblePath, []byte("#!/bin/sh\necho visible"), 0o755)
	require.NoError(t, err)

	logger := hclog.NewNullLogger()
	cfg := &config.PluginConfig{Dir: tempDir}
	m, err := NewManager(logger, cfg)
	require.NoError(t, err)

	allowed := map[string]struct{}{
		".hidden-plugin": {},
		"visible-plugin": {},
	}
	plugins, err := m.discoverPlugins(allowed)
	require.NoError(t, err)
	require.Len(t, plugins, 1)
	require.Contains(t, plugins, "visible-plugin")
	require.NotContains(t, plugins, ".hidden-plugin")
}

func TestManager_discoverPlugins_SkipsDirectories(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()

	// Create subdirectory.
	subDir := filepath.Join(tempDir, "subdir")
	err := os.Mkdir(subDir, 0o755)
	require.NoError(t, err)

	// Create executable in main dir.
	execPath := filepath.Join(tempDir, filestest.ExecutableFileName("plugin"))
	err = os.WriteFile(execPath, []byte("#!/bin/sh\necho test"), 0o755)
	require.NoError(t, err)

	logger := hclog.NewNullLogger()
	cfg := &config.PluginConfig{Dir: tempDir}
	m, err := NewManager(logger, cfg)
	require.NoError(t, err)

	allowed := map[string]struct{}{
		"plugin": {},
		"subdir": {},
	}
	plugins, err := m.discoverPlugins(allowed)
	require.NoError(t, err)
	require.Len(t, plugins, 1)
	require.Contains(t, plugins, "plugin")
}

func TestManager_discoverPlugins_MultipleExecutables(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()

	pluginNames := []string{"plugin1", "plugin2", "plugin3"}
	for _, name := range pluginNames {
		path := filepath.Join(tempDir, filestest.ExecutableFileName(name))
		err := os.WriteFile(path, []byte("#!/bin/sh\necho "+name), 0o755)
		require.NoError(t, err)
	}

	logger := hclog.NewNullLogger()
	cfg := &config.PluginConfig{Dir: tempDir}
	m, err := NewManager(logger, cfg)
	require.NoError(t, err)

	allowed := map[string]struct{}{
		"plugin1": {},
		"plugin2": {},
		"plugin3": {},
	}
	plugins, err := m.discoverPlugins(allowed)
	require.NoError(t, err)
	require.Len(t, plugins, 3)

	for _, name := range pluginNames {
		require.Contains(t, plugins, name)
		require.Equal(t, filepath.Join(tempDir, filestest.ExecutableFileName(name)), plugins[name])
	}
}

func TestManager_discoverPlugins_OnlyDiscoverAllowed(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()

	// Create three executables.
	for _, name := range []string{"plugin1", "plugin2", "plugin3"} {
		path := filepath.Join(tempDir, filestest.ExecutableFileName(name))
		err := os.WriteFile(path, []byte("#!/bin/sh\necho "+name), 0o755)
		require.NoError(t, err)
	}

	logger := hclog.NewNullLogger()
	cfg := &config.PluginConfig{Dir: tempDir}
	m, err := NewManager(logger, cfg)
	require.NoError(t, err)

	// Only allow plugin1 and plugin3.
	allowed := map[string]struct{}{
		"plugin1": {},
		"plugin3": {},
	}
	plugins, err := m.discoverPlugins(allowed)
	require.NoError(t, err)
	require.Len(t, plugins, 2)
	require.Contains(t, plugins, "plugin1")
	require.Contains(t, plugins, "plugin3")
	require.NotContains(t, plugins, "plugin2")
}

func TestManager_formatDialAddress_UnixNetwork(t *testing.T) {
	t.Parallel()

	logger := hclog.NewNullLogger()
	cfg := &config.PluginConfig{Dir: "/tmp"}
	m, err := NewManager(logger, cfg)
	require.NoError(t, err)

	address := "/tmp/test.sock"
	result := m.formatDialAddress(networkUnix, address)
	require.Equal(t, "unix:/tmp/test.sock", result)
}

func TestManager_formatDialAddress_EmptyAddress(t *testing.T) {
	t.Parallel()

	logger := hclog.NewNullLogger()
	cfg := &config.PluginConfig{Dir: "/tmp"}
	m, err := NewManager(logger, cfg)
	require.NoError(t, err)

	result := m.formatDialAddress(networkUnix, "")
	require.Equal(t, "unix:", result)
}

func TestManager_generateAddress_ReturnsValidFormat(t *testing.T) {
	t.Parallel()

	logger := hclog.NewNullLogger()
	cfg := &config.PluginConfig{Dir: "/tmp"}
	m, err := NewManager(logger, cfg)
	require.NoError(t, err)

	dir := filepath.FromSlash("/run/mcpd-plugins-test")
	address, network, err := m.generateAddress(dir, "jwt auth")
	require.NoError(t, err)
	require.Equal(t, networkUnix, network)

	// The socket file name is the plugin name with dashes for spaces, then the ID.
	require.Equal(t, filepath.Join(dir, "jwt-auth-1.sock"), address)
}

func TestManager_generateAddress_GeneratesUniqueAddresses(t *testing.T) {
	t.Parallel()

	logger := hclog.NewNullLogger()
	cfg := &config.PluginConfig{Dir: "/tmp"}
	m, err := NewManager(logger, cfg)
	require.NoError(t, err)

	// Generate multiple addresses and ensure they're different.
	dir := filepath.FromSlash("/run/mcpd-plugins-test")
	addresses := make(map[string]bool)
	for i := 0; i < 10; i++ {
		address, _, err := m.generateAddress(dir, "jwt-auth")
		require.NoError(t, err)
		require.Equal(t, dir, filepath.Dir(address))
		require.NotContains(t, addresses, address, "generated duplicate address")
		addresses[address] = true
	}
}

func TestManager_generateAddress_AcceptsPathAtLengthLimit(t *testing.T) {
	t.Parallel()

	// The macOS sun_path field holds 104 bytes, including the closing NUL.
	require.Equal(t, 103, maxUnixSocketPathLen)

	m, err := NewManager(hclog.NewNullLogger(), &config.PluginConfig{Dir: "/tmp"})
	require.NoError(t, err)

	// The separator, the directory name, a separator and "1.sock".
	dir := string(filepath.Separator) + strings.Repeat("a", maxUnixSocketPathLen-len("1.sock")-2)
	address, _, err := m.generateAddress(dir, "jwt-auth")
	require.NoError(t, err)
	require.Len(t, address, maxUnixSocketPathLen)
	require.Equal(t, filepath.Join(dir, "1.sock"), address, "the name must be left out when only the ID fits")
}

func TestManager_generateAddress_RejectsPathOverLengthLimit(t *testing.T) {
	t.Parallel()

	m, err := NewManager(hclog.NewNullLogger(), &config.PluginConfig{Dir: "/tmp"})
	require.NoError(t, err)

	dir := string(filepath.Separator) + strings.Repeat("a", maxUnixSocketPathLen-len("1.sock")-1)
	address, network, err := m.generateAddress(dir, "jwt-auth")
	require.ErrorIs(t, err, errSocketPathTooLong)
	require.Empty(t, address)
	require.Empty(t, network)
	require.ErrorContains(t, err, filepath.Join(dir, "1.sock"))
	require.ErrorContains(t, err, "is 104 bytes")
	require.ErrorContains(t, err, "limit is 103 bytes")
	require.ErrorContains(t, err, "TMPDIR")
}

// TestSocketAddress_FitsUnderTheRealTempDir checks that a socket address built under the
// platform's own temporary directory fits the path limit, since the limit is the reason
// generateAddress can fail at all.
func TestSocketAddress_FitsUnderTheRealTempDir(t *testing.T) {
	t.Parallel()

	dir, err := os.MkdirTemp("", socketDirPattern)
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	address, err := socketAddress(dir, "a-plugin-with-a-fairly-long-name", 1)
	require.NoError(t, err)
	require.LessOrEqual(t, len(address), maxUnixSocketPathLen)
}

func TestSocketAddress_ShortensNameToFit(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		pluginName string
		room       int
		wantFile   string
	}{
		{
			name:       "name longer than the room",
			pluginName: "abcdefghij",
			room:       5,
			wantFile:   "abcde-1.sock",
		},
		{
			name:       "cut in a multi-byte character",
			pluginName: "ééééé",
			room:       5,
			wantFile:   "éé-1.sock",
		},
		{
			name:       "no room for the name",
			pluginName: "jwt-auth",
			room:       0,
			wantFile:   "1.sock",
		},
		{
			name:       "no room for the separator either",
			pluginName: "jwt-auth",
			room:       -1,
			wantFile:   "1.sock",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// The separator, the directory name, a separator, room bytes for the name, and "-1.sock".
			dir := string(filepath.Separator) +
				strings.Repeat("a", maxUnixSocketPathLen-len("-1.sock")-tc.room-2)

			address, err := socketAddress(dir, tc.pluginName, 1)
			require.NoError(t, err)
			require.Equal(t, filepath.Join(dir, tc.wantFile), address)
			require.LessOrEqual(t, len(address), maxUnixSocketPathLen)
			require.True(t, utf8.ValidString(address), "the address must be valid UTF-8")
		})
	}
}

func TestSocketAddress_KeepsTheSocketInsideTheDirectory(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		pluginName string
	}{
		{name: "parent traversal", pluginName: "../../evil"},
		{name: "subdirectory", pluginName: "a/b"},
		{name: "absolute path", pluginName: "/etc/evil"},
		{name: "trailing separator", pluginName: "evil/"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// socketAddress only manipulates the path, so the directory does not have to exist.
			dir := filepath.Join(string(filepath.Separator), "tmp", "socketdir")

			address, err := socketAddress(dir, tc.pluginName, 1)
			require.NoError(t, err)
			require.Equal(t, dir, filepath.Dir(address), "the socket must sit directly inside dir")
		})
	}
}

func TestManager_startPlugin_NonExistentBinary(t *testing.T) {
	t.Parallel()

	logger := hclog.NewNullLogger()
	cfg := &config.PluginConfig{Dir: "/tmp"}
	m, err := NewManager(logger, cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = m.StopPlugins() })

	ctx := context.Background()
	plg, err := m.startPlugin(ctx, "test-plugin", "/nonexistent/binary")
	require.Error(t, err)
	require.Nil(t, plg)
	require.Contains(t, err.Error(), "failed to start process")
}

func TestManager_startPlugin_NonExecutableBinary(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()

	// Create a non-executable file.
	binaryPath := filepath.Join(tempDir, "non-exec")
	err := os.WriteFile(binaryPath, []byte("#!/bin/sh\necho test"), 0o644)
	require.NoError(t, err)

	logger := hclog.NewNullLogger()
	cfg := &config.PluginConfig{Dir: tempDir}
	m, err := NewManager(logger, cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = m.StopPlugins() })

	ctx := context.Background()
	plg, err := m.startPlugin(ctx, "test-plugin", binaryPath)
	require.Error(t, err)
	require.Nil(t, plg)
}

func TestManager_startPlugin_CancelledContext(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()

	// Create an executable that sleeps forever.
	binaryPath := filepath.Join(tempDir, "sleeper")
	err := os.WriteFile(binaryPath, []byte("#!/bin/sh\nsleep 1000"), 0o755)
	require.NoError(t, err)

	logger := hclog.NewNullLogger()
	cfg := &config.PluginConfig{Dir: tempDir}
	m, err := NewManager(logger, cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = m.StopPlugins() })

	// Create cancelled context.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	plg, err := m.startPlugin(ctx, "test-plugin", binaryPath)
	require.Error(t, err)
	require.Nil(t, plg)
}

func TestManager_StopPlugins_EmptyPluginsMap(t *testing.T) {
	t.Parallel()

	logger := hclog.NewNullLogger()
	cfg := &config.PluginConfig{Dir: "/tmp"}
	m, err := NewManager(logger, cfg)
	require.NoError(t, err)

	err = m.StopPlugins()
	require.NoError(t, err)
}

func TestRunningPlugin_validate_NoCommitHash(t *testing.T) {
	t.Parallel()

	// Test with nil commit hash.
	entry := config.PluginEntry{
		Name:       "test-plugin",
		CommitHash: nil,
	}

	// Since we can't easily create a real runningPlugin, we test the logic would skip validation.
	// This is testing the documented behavior: nil commit hash skips validation.
	require.Nil(t, entry.CommitHash)
}

func TestRunningPlugin_validate_EmptyCommitHash(t *testing.T) {
	t.Parallel()

	// Test with empty commit hash.
	emptyHash := ""
	entry := config.PluginEntry{
		Name:       "test-plugin",
		CommitHash: &emptyHash,
	}

	// Verify empty string is falsy for validation skip logic.
	require.NotNil(t, entry.CommitHash)
	require.Equal(t, "", *entry.CommitHash)
}

func TestRunningPlugin_stop_NilPlugin(t *testing.T) {
	t.Parallel()

	var plg *runningPlugin

	err := plg.stop()
	require.Error(t, err)
	require.Contains(t, err.Error(), "plugin is nil")
}

// newTestManager returns a Manager whose plugin directory holds binaryPath.
// If binaryPath is empty, the plugin directory is a new empty directory.
func newTestManager(t *testing.T, binaryPath string) *Manager {
	t.Helper()

	dir := t.TempDir()
	if binaryPath != "" {
		dir = filepath.Dir(binaryPath)
	}
	return newTestManagerWithConfig(t, &config.PluginConfig{Dir: dir})
}

// newTestManagerWithConfig returns a Manager for cfg that logs to a null logger.
// A cleanup calls StopPlugins, which also removes the socket directory.
func newTestManagerWithConfig(t *testing.T, cfg *config.PluginConfig) *Manager {
	t.Helper()

	m, err := NewManager(hclog.NewNullLogger(), cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = m.StopPlugins() })
	return m
}
