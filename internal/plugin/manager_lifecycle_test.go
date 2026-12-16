package plugin

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestManager_StartPlugins_RunsAPluginOverAUnixSocket is an integration test: it compiles the
// fixture plugin under testdata/fixtureplugin, starts it as a real process, and talks to it over a
// real gRPC Unix domain socket. It is skipped under -short so the default unit-test path stays
// fast.
//
// Unix domain sockets are the only plugin transport, so this runs on every platform rather than
// only the Unix-like ones, and it asserts nothing that depends on POSIX semantics.
func TestManager_StartPlugins_RunsAPluginOverAUnixSocket(t *testing.T) {
	skipIfShort(t)
	t.Parallel()

	binaryPath := buildFixturePlugin(t, fixtureModeHealthy)
	m := newTestManagerWithPlugin(t, binaryPath)

	// StartPlugins discovers the binary, launches it with --address and --network, dials the
	// socket and calls GetMetadata on it, so a nil error here covers the whole handshake and one
	// request.
	middleware, err := m.StartPlugins(context.Background())
	require.NoError(t, err)
	require.NotNil(t, middleware)

	m.mu.RLock()
	plg, registered := m.plugins[fixturePluginName(binaryPath)]
	var address, network string
	if registered {
		address, network = plg.address, plg.network
	}
	m.mu.RUnlock()

	require.True(t, registered, "the configured plugin is registered once it has started")
	require.Equal(t, networkUnix, network, "the plugin transport is a Unix socket")

	socketDir := testSocketDir(t, m)
	require.NotEmpty(t, socketDir, "a started plugin has a socket directory")
	require.DirExists(t, socketDir)
	require.Equal(t, socketDir, filepath.Dir(address),
		"the socket sits directly inside the socket directory")
	require.LessOrEqual(t, len(address), maxUnixSocketPathLen,
		"the socket path fits the platform limit")

	require.NoError(t, m.StopPlugins())

	require.NoDirExists(t, socketDir, "stopping the plugins removes the socket directory")
	require.Empty(t, testSocketDir(t, m), "the next start creates a new socket directory")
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
