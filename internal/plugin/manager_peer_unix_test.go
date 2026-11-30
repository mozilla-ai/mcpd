//go:build unix

package plugin

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"

	"github.com/hashicorp/go-hclog"
	"github.com/stretchr/testify/require"
)

// fixtureModeChildServes mirrors modeChildServes in testdata/fixtureplugin/main.go.
const fixtureModeChildServes = "child-serves"

// rawFileConn is a net.Conn whose file descriptor is a regular file.
// Only SyscallConn works.
type rawFileConn struct {
	net.Conn
	file *os.File
}

func (c rawFileConn) SyscallConn() (syscall.RawConn, error) { return c.file.SyscallConn() }

// TestManager_startPlugin_AllowsAServingChild checks that a plugin can serve
// from a child process, because the child runs as the same user as mcpd.
func TestManager_startPlugin_AllowsAServingChild(t *testing.T) {
	skipUnlessPeerCredSupported(t)
	skipIfShort(t)
	t.Parallel()

	binaryPath := newFixturePlugin(t, fixtureModeChildServes)
	m := newTestManager(t, binaryPath)

	plg, err := m.startPlugin(context.Background(), fixtureModeChildServes, binaryPath)
	require.NoError(t, err)
	require.NotNil(t, plg)
	t.Cleanup(func() {
		_ = killProcessGroup(plg.cmd)
		_ = plg.conn.Close()
		_ = os.Remove(plg.address)
	})

	peer := testPeerCred(t, plg.address)
	require.NotEqual(t, plg.cmd.Process.Pid, peer.pid, "the child must be the process that listens")
	require.Equal(t, os.Geteuid(), peer.uid, "the child must run as the same user as mcpd")

	require.NoError(t, plg.instance.CheckHealth(context.Background()))
}

func TestReadPeerCred_ReadsListenerProcess(t *testing.T) {
	skipUnlessPeerCredSupported(t)
	t.Parallel()

	path := shortSocketPath(t)
	l, err := net.Listen(networkUnix, path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })

	conn, err := net.Dial(networkUnix, path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	cred, err := readPeerCred(conn)
	require.NoError(t, err)
	require.Equal(t, os.Geteuid(), cred.uid)
	require.Equal(t, os.Getpid(), cred.pid)
}

func TestReadPeerCred_FailsOnClosedConn(t *testing.T) {
	t.Parallel()

	path := shortSocketPath(t)
	l, err := net.Listen(networkUnix, path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })

	conn, err := net.Dial(networkUnix, path)
	require.NoError(t, err)
	require.NoError(t, conn.Close())

	cred, err := readPeerCred(conn)
	require.ErrorIs(t, err, errPeerIdentity)
	require.Zero(t, cred)
}

func TestReadPeerCred_FailsWhenGetsockoptFails(t *testing.T) {
	t.Parallel()
	skipUnlessPeerCredSupported(t)

	// getsockopt on a regular file fails with ENOTSOCK.
	f, err := os.CreateTemp(t.TempDir(), "not-a-socket")
	require.NoError(t, err)
	t.Cleanup(func() { _ = f.Close() })

	cred, err := readPeerCred(rawFileConn{file: f})
	require.ErrorIs(t, err, errPeerIdentity)
	require.NotErrorIs(t, err, errNoPeerCred, "a real failure must not read as an unsupported platform")
	require.Zero(t, cred)
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		require.ErrorIs(t, err, syscall.ENOTSOCK)
	}
}

func TestPeerDialer_IgnoresAddressAndAllowsPluginProcess(t *testing.T) {
	skipUnlessPeerCredSupported(t)
	t.Parallel()

	path := shortSocketPath(t)
	l, err := net.Listen(networkUnix, path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })

	// The test process listens, so it is the plugin process here.
	d := newPeerDialer(hclog.NewNullLogger(), path)
	conn, err := d.contextDialer(context.Background(), "unix:///nonexistent/other.sock")
	require.NoError(t, err)
	require.NoError(t, conn.Close())
}

// testPeerCred connects to the unix socket at path and returns the peer credentials.
func testPeerCred(t *testing.T, path string) peerCred {
	t.Helper()

	conn, err := net.Dial(networkUnix, path)
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()

	cred, err := readPeerCred(conn)
	require.NoError(t, err)
	return cred
}

// shortSocketPath returns a socket path in a new directory under /tmp.
// t.TempDir() can make a path longer than the macOS limit.
func shortSocketPath(t *testing.T) string {
	t.Helper()

	dir, err := os.MkdirTemp("/tmp", "mcpd-peer-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "s.sock")
}

// skipUnlessPeerCredSupported skips the test on platforms where mcpd cannot
// read peer credentials.
func skipUnlessPeerCredSupported(t *testing.T) {
	t.Helper()

	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skipf("mcpd cannot read peer credentials on %s", runtime.GOOS)
	}
}
