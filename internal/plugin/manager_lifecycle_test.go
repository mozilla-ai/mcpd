package plugin

import (
	"context"
	"net/url"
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

// TestFormatDialAddress_MeetsTheResolverContract checks the two things the gRPC Unix resolver
// requires of a target: the URL has to parse, and it has to carry an empty authority, because the
// resolver refuses a target that names one. The socket path reaches the resolver as the URL's
// path or, when the path is empty, its opaque part.
//
// The addresses are written out rather than built from the running platform, so each form is
// checked everywhere instead of only on the platform that produces it.
func TestFormatDialAddress_MeetsTheResolverContract(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		address string
	}{
		{
			name:    "a Unix socket path",
			address: "/tmp/mcpd-plugins-1/a-plugin-1.sock",
		},
		{
			name:    "a Windows socket path, whose drive letter holds a colon",
			address: `C:\Users\someone\AppData\Local\Temp\mcpd-plugins-1\a-plugin-1.sock`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			m := newTestManager(t, "")

			target, err := url.Parse(m.formatDialAddress(networkUnix, tc.address))
			require.NoError(t, err, "the target must parse as a URL")
			require.Equal(t, networkUnix, target.Scheme)
			require.Empty(t, target.Host, "the resolver refuses a target that names an authority")

			endpoint := target.Path
			if endpoint == "" {
				endpoint = target.Opaque
			}
			require.Equal(t, tc.address, endpoint, "the resolver must see the socket path unchanged")
		})
	}
}
