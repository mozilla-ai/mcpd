//go:build unix

package plugin

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mozilla-ai/mcpd/internal/config"
)

const (
	// testNobodyHelperEnv makes the test binary run runTestNobodyHelper instead of the tests.
	testNobodyHelperEnv = "MCPD_TEST_NOBODY_HELPER"

	// testNobodyUID and testNobodyGID identify user nobody on Linux.
	testNobodyUID = 65534
	testNobodyGID = 65534
)

func TestMain(m *testing.M) {
	if os.Getenv(testNobodyHelperEnv) == "1" {
		os.Exit(runTestNobodyHelper())
	}
	os.Exit(m.Run())
}

// TestManager_startPlugin_IgnoresListenerAtOldPredictedPath covers AE1.
// Another process listens at the path that older releases gave to the first
// plugin of a run. The plugin must start normally and the listener must get
// no connection.
func TestManager_startPlugin_IgnoresListenerAtOldPredictedPath(t *testing.T) {
	skipIfShort(t)
	t.Parallel()

	binaryPath := newFixturePlugin(t, fixtureModeHealthy)
	m := newTestManager(t, binaryPath)

	oldPath := filepath.Join(os.TempDir(), fmt.Sprintf("plugin-%s-1.sock", filepath.Base(binaryPath)))
	squatter, err := net.Listen(networkUnix, oldPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = squatter.Close() })

	var accepted atomic.Int32
	acceptDone := make(chan struct{})
	go func() {
		defer close(acceptDone)
		for {
			conn, err := squatter.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			_ = conn.Close()
		}
	}()

	plg, startErr := m.startPlugin(context.Background(), fixtureModeHealthy, binaryPath)
	if plg != nil {
		t.Cleanup(func() { killTestPlugin(plg) })
	}

	// Close the listener and wait for the accept loop, so the count is final.
	require.NoError(t, squatter.Close())
	<-acceptDone

	require.Zero(t, accepted.Load(), "mcpd must not connect to the listener at the old predicted path")
	require.NoError(t, startErr, "a listener at the old predicted path must not stop the plugin start")
	require.NotEqual(t, oldPath, plg.address)
}

func TestManager_startPlugin_UsesPrivateSocketDirectory(t *testing.T) {
	skipIfShort(t)
	t.Parallel()

	binaryPath := newFixturePlugin(t, fixtureModeHealthy)
	m := newTestManager(t, binaryPath)

	plg := startTestPlugin(t, m, binaryPath)
	dir := filepath.Dir(plg.address)

	require.True(t, strings.HasPrefix(filepath.Base(dir), "mcpd-plugins-"),
		"the socket directory %q must have the mcpd-plugins- prefix", dir)
	require.Equal(t, evalSymlinks(t, os.TempDir()), evalSymlinks(t, filepath.Dir(dir)),
		"the socket directory must be directly under os.TempDir()")
	// socketAddress shortens the name to fit the path limit, so assert a prefix of it.
	socketName := filepath.Base(plg.address)
	require.Regexp(t, `^.+-[0-9]+\.sock$`, socketName,
		"the socket file name must hold a plugin name and an ID")
	namePart := socketName[:strings.LastIndex(socketName, "-")]
	require.True(t, strings.HasPrefix(filepath.Base(binaryPath), namePart),
		"the socket file name %s must start with the plugin name %s", socketName, filepath.Base(binaryPath))

	info, err := os.Lstat(dir)
	require.NoError(t, err)
	require.Equal(t, os.ModeDir, info.Mode().Type(), "the socket directory must be a real directory")
	require.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	st, ok := info.Sys().(*syscall.Stat_t)
	require.True(t, ok)
	require.Equal(t, os.Geteuid(), int(st.Uid), "the effective user must own the socket directory")
}

func TestManager_ensureSocketDir_EachManagerGetsItsOwnDirectory(t *testing.T) {
	t.Parallel()

	first := newTestManager(t, "")
	second := newTestManager(t, "")

	firstDir, err := first.ensureSocketDir()
	require.NoError(t, err)
	secondDir, err := second.ensureSocketDir()
	require.NoError(t, err)
	require.NotEqual(t, firstDir, secondDir)

	again, err := first.ensureSocketDir()
	require.NoError(t, err)
	require.Equal(t, firstDir, again, "a manager must keep its directory until StopPlugins")
}

func TestManager_StopPlugins_RemovesSocketDirectoryAndNextStartMakesANewOne(t *testing.T) {
	skipIfShort(t)
	t.Parallel()

	binaryPath := newFixturePlugin(t, fixtureModeHealthy)
	m := newTestManagerWithPlugin(t, binaryPath)

	_, err := m.StartPlugins(context.Background())
	require.NoError(t, err)
	firstDir := testSocketDir(t, m)
	plg := m.plugins[filepath.Base(binaryPath)]
	require.NotNil(t, plg)
	require.Equal(t, firstDir, filepath.Dir(plg.address))
	require.FileExists(t, plg.address)
	require.NoError(t, os.WriteFile(filepath.Join(firstDir, "extra"), nil, 0o600))

	require.NoError(t, m.StopPlugins())
	require.NoDirExists(t, firstDir, "StopPlugins must remove the socket directory and its contents")
	require.Empty(t, testSocketDir(t, m))

	_, err = m.StartPlugins(context.Background())
	require.NoError(t, err)
	secondDir := testSocketDir(t, m)
	require.DirExists(t, secondDir)
	require.NotEqual(t, firstDir, secondDir, "a start after StopPlugins must make a new directory")

	require.NoError(t, m.StopPlugins())
	require.NoDirExists(t, secondDir)
}

func TestManager_StopPlugins_RemovesSocketDirectoryAfterFailedStart(t *testing.T) {
	skipIfShort(t)
	t.Parallel()

	binaryPath := newFixturePlugin(t, fixtureModeConfigureFail)
	m := newTestManagerWithPlugin(t, binaryPath)

	_, err := m.StartPlugins(context.Background())
	require.ErrorContains(t, err, "error configuring plugin")
	dir := testSocketDir(t, m)
	require.DirExists(t, dir)

	require.NoError(t, m.StopPlugins())
	require.NoDirExists(t, dir)
}

func TestManager_startPlugin_RejectsTooLongSocketPath(t *testing.T) {
	skipIfShort(t)
	// NOTE: This test cannot run in parallel because t.Setenv forbids it.

	binaryPath := newFixturePlugin(t, fixtureModeHealthy)
	m := newTestManager(t, binaryPath)

	deepDir := t.TempDir()
	for len(deepDir) <= maxUnixSocketPathLen {
		deepDir = filepath.Join(deepDir, strings.Repeat("d", 32))
	}
	require.NoError(t, os.MkdirAll(deepDir, 0o700))
	t.Setenv("TMPDIR", deepDir)

	plg, err := m.startPlugin(context.Background(), fixtureModeHealthy, binaryPath)
	require.ErrorIs(t, err, errSocketPathTooLong)
	require.Nil(t, plg)
	require.Contains(t, err.Error(), deepDir, "the error must name the socket path")
	require.Contains(t, err.Error(), "limit is 103 bytes")
	require.Contains(t, err.Error(), "TMPDIR")
	require.False(t, anyProcessRunningFor(t, binaryPath), "the start must fail before the plugin process starts")

	dir := testSocketDir(t, m)
	require.NoError(t, m.StopPlugins())
	require.NoDirExists(t, dir)
}

// TestManager_socketDir_OtherUserCannotUseDirectory runs a helper as user
// nobody. The helper must not bind or connect in the private directory. It
// must bind and connect in a control directory with the same parent, so a
// failure in the private directory comes from the private directory mode.
func TestManager_socketDir_OtherUserCannotUseDirectory(t *testing.T) {
	if runtime.GOOS != "linux" || os.Geteuid() != 0 {
		t.Skip("needs root on Linux to run a helper as user nobody")
	}
	skipIfShort(t)
	t.Parallel()

	m := newTestManager(t, "")
	privateDir, err := m.ensureSocketDir()
	require.NoError(t, err)

	controlDir, err := os.MkdirTemp(filepath.Dir(privateDir), "mcpd-control-*")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(controlDir) })
	require.NoError(t, os.Chmod(controlDir, 0o777))

	for _, dir := range []string{privateDir, controlDir} {
		target := filepath.Join(dir, "target.sock")
		l, err := net.Listen(networkUnix, target)
		require.NoError(t, err)
		t.Cleanup(func() { _ = l.Close() })
		// Linux needs write permission on the socket file for connect.
		require.NoError(t, os.Chmod(target, 0o777))
	}

	cmd := exec.Command(copyTestBinaryForNobody(t))
	cmd.Env = []string{
		testNobodyHelperEnv + "=1",
		"MCPD_TEST_PRIVATE_DIR=" + privateDir,
		"MCPD_TEST_CONTROL_DIR=" + controlDir,
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential: &syscall.Credential{Uid: testNobodyUID, Gid: testNobodyGID},
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	require.NoError(t, err, "the helper must run as nobody and exit 0, stderr:\n%s", stderr.String())

	require.Equal(t,
		"bind_private=EACCES\nconnect_private=EACCES\nbind_control=OK\nconnect_control=OK\n",
		string(out),
		"nobody must get EACCES in the private directory and succeed in the control directory",
	)
}

// runTestNobodyHelper runs in the helper process. It tries to bind a socket and
// to connect to target.sock in the private and control directories. It
// prints the errno name of each attempt.
func runTestNobodyHelper() int {
	for _, kind := range []string{"private", "control"} {
		dir := os.Getenv("MCPD_TEST_" + strings.ToUpper(kind) + "_DIR")
		if dir == "" {
			fmt.Fprintf(os.Stderr, "MCPD_TEST_%s_DIR is not set\n", strings.ToUpper(kind))
			return 2
		}

		l, err := net.Listen(networkUnix, filepath.Join(dir, "nobody.sock"))
		if err == nil {
			_ = l.Close()
		}
		fmt.Printf("bind_%s=%s\n", kind, errnoName(err))

		conn, err := net.Dial(networkUnix, filepath.Join(dir, "target.sock"))
		if err == nil {
			_ = conn.Close()
		}
		fmt.Printf("connect_%s=%s\n", kind, errnoName(err))
	}
	return 0
}

// errnoName returns OK for a nil error, and the errno name for a known errno.
func errnoName(err error) string {
	if err == nil {
		return "OK"
	}
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return "error: " + err.Error()
	}
	switch errno {
	case syscall.EACCES:
		return "EACCES"
	case syscall.EPERM:
		return "EPERM"
	case syscall.ENOENT:
		return "ENOENT"
	default:
		return fmt.Sprintf("errno %d (%v)", int(errno), errno)
	}
}

// copyTestBinaryForNobody copies the test binary into a new directory under
// /tmp that all users can open. The go test work directory is private to
// root, so user nobody cannot run the binary from there.
func copyTestBinaryForNobody(t *testing.T) string {
	t.Helper()

	self, err := os.Executable()
	require.NoError(t, err)
	data, err := os.ReadFile(self)
	require.NoError(t, err)

	dir, err := os.MkdirTemp("/tmp", "mcpd-nobody-helper-*")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	require.NoError(t, os.Chmod(dir, 0o755))

	helper := filepath.Join(dir, "helper")
	require.NoError(t, os.WriteFile(helper, data, 0o755))
	require.NoError(t, os.Chmod(helper, 0o755))
	return helper
}

// newTestManagerWithPlugin returns a Manager that StartPlugins can use. Its
// configuration has one authentication plugin: the binary at binaryPath. A
// cleanup calls StopPlugins.
func newTestManagerWithPlugin(t *testing.T, binaryPath string) *Manager {
	t.Helper()

	return newTestManagerWithConfig(t, &config.PluginConfig{
		Dir: filepath.Dir(binaryPath),
		Authentication: []config.PluginEntry{{
			Name:  filepath.Base(binaryPath),
			Flows: []config.Flow{config.FlowRequest},
		}},
	})
}

// startTestPlugin starts the fixture at binaryPath with startPlugin and
// registers a cleanup that kills it.
func startTestPlugin(t *testing.T, m *Manager, binaryPath string) *runningPlugin {
	t.Helper()

	plg, err := m.startPlugin(context.Background(), filepath.Base(binaryPath), binaryPath)
	require.NoError(t, err)
	require.NotNil(t, plg)
	t.Cleanup(func() { killTestPlugin(plg) })
	return plg
}

// killTestPlugin kills a plugin without the graceful Stop RPC, which the
// healthy fixture ignores. It also removes the plugin socket.
func killTestPlugin(plg *runningPlugin) {
	_ = plg.cmd.Process.Kill()
	_ = plg.conn.Close()
	_ = os.Remove(plg.address)
}

// evalSymlinks resolves path. On macOS, os.TempDir() is below /var, which is
// a symlink to /private/var.
func evalSymlinks(t *testing.T, path string) string {
	t.Helper()

	resolved, err := filepath.EvalSymlinks(path)
	require.NoError(t, err)
	return resolved
}
