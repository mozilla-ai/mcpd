package daemon

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/go-hclog"
	"github.com/stretchr/testify/require"

	"github.com/mozilla-ai/mcpd/internal/config"
	"github.com/mozilla-ai/mcpd/internal/domain"
	"github.com/mozilla-ai/mcpd/internal/runtime"
)

// The tests in this file are integration tests: each one compiles the fixture
// server under testdata/fixtureserver, starts it as a real child process, and
// completes a real MCP handshake with it. They are skipped under -short so the
// default unit-test path stays fast. None of them calls t.Parallel, because
// each one uses t.Setenv to put the fixture on PATH.

const (
	// fixtureModeExitOnTrigger and fixtureModeStderrOnTrigger mirror
	// the mode constants of the same meaning in
	// testdata/fixtureserver/main.go; the value is baked into each fixture
	// binary at build time via -ldflags "-X main.mode=...".
	fixtureModeExitOnTrigger   = "exit-on-trigger"
	fixtureModeStderrOnTrigger = "stderr-on-trigger"

	// fixtureSecondStderrMarker is the second of the two messages the fixture
	// writes to its stderr, and mirrors secondStderrMarker in the fixture. The
	// daemon parses the LEVEL:LOGGER:MESSAGE form, so only this final segment
	// reaches the log. Asserting on the second line rather than the first is
	// what distinguishes a reader that keeps going from one that logs a single
	// line and stops.
	fixtureSecondStderrMarker = "stderr-after-startup-second"

	// fixtureTriggerEnvVar mirrors triggerEnvVar in the fixture.
	fixtureTriggerEnvVar = "FIXTURE_STDERR_TRIGGER"

	// stderrReaderFrame matches the stderr reader goroutine in a stack dump.
	// It names an anonymous closure, so it tracks the shape of
	// startMCPServer rather than a stable symbol.
	stderrReaderFrame = "(*Daemon).startMCPServer.func"
)

// fixtureDaemon is a daemon wired to the fixture server, with the handles a
// test needs to drive it.
type fixtureDaemon struct {
	daemon *Daemon

	// logs holds everything the daemon logged.
	logs *lockedBuffer

	server runtime.Server

	// trigger is the file whose creation releases the fixture's mode action.
	trigger string
}

// lockedBuffer collects log output written concurrently by the daemon's
// goroutines.
type lockedBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

// String returns everything written so far.
func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

// Write appends p to the buffer and never fails.
func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p)
}

// TestDaemon_StartMCPServer_LogsServerStderrAfterStart is the control for
// TestDaemon_StartMCPServers_LogsServerStderrAfterStartup. It starts the
// fixture through startMCPServer with a context that stays live, which is the
// only difference between the two tests.
func TestDaemon_StartMCPServer_LogsServerStderrAfterStart(t *testing.T) {
	skipIfShort(t)

	f := newFixtureDaemon(t, fixtureModeStderrOnTrigger)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	require.NoError(t, f.daemon.startMCPServer(ctx, f.server))
	require.Equal(t, []domain.ServerName{f.server.Name()}, f.daemon.clientManager.List())

	require.NoError(t, os.WriteFile(f.trigger, nil, 0o600))

	require.Eventually(t, func() bool {
		return strings.Contains(f.logs.String(), fixtureSecondStderrMarker)
	}, 10*time.Second, 50*time.Millisecond, "stderr written after start was not logged")
}

// TestDaemon_StartMCPServer_StopsReadingWhenServerExits covers the other end of
// the stderr reader's life. Once a server's process exits its stream is done,
// and the reader has to finish rather than re-read an exhausted stream.
func TestDaemon_StartMCPServer_StopsReadingWhenServerExits(t *testing.T) {
	skipIfShort(t)

	f := newFixtureDaemon(t, fixtureModeExitOnTrigger)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	// Counting against a baseline keeps both assertions below independent of
	// readers that other tests have left running.
	baseline := stderrReaderCount(t)

	require.NoError(t, f.daemon.startMCPServer(ctx, f.server))
	require.Equal(t, []domain.ServerName{f.server.Name()}, f.daemon.clientManager.List())

	// Assert the reader is running before asserting it stops, so a frame name
	// that has drifted fails here rather than satisfying the check below by
	// never appearing at all.
	require.Equal(t, baseline+1, stderrReaderCount(t), "the stderr reader is not running")

	// The fixture exits on the trigger, which ends the reader's stream while
	// the server is still registered and the context is still live.
	require.NoError(t, os.WriteFile(f.trigger, nil, 0o600))

	require.Eventually(t, func() bool {
		return stderrReaderCount(t) == baseline
	}, 10*time.Second, 50*time.Millisecond, "the stderr reader did not finish after the server exited")
}

// TestDaemon_StartMCPServers_LogsServerStderrAfterStartup covers the daemon's
// own startup path. A server that is still registered and whose caller's
// context is still live must keep having its stderr logged after startup has
// finished.
func TestDaemon_StartMCPServers_LogsServerStderrAfterStartup(t *testing.T) {
	skipIfShort(t)

	f := newFixtureDaemon(t, fixtureModeStderrOnTrigger)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	require.NoError(t, f.daemon.startMCPServers(ctx))
	require.Equal(t, []domain.ServerName{f.server.Name()}, f.daemon.clientManager.List())
	require.NoError(t, ctx.Err(), "the caller's context must still be live after startup")

	require.NoError(t, os.WriteFile(f.trigger, nil, 0o600))

	require.Eventually(t, func() bool {
		return strings.Contains(f.logs.String(), fixtureSecondStderrMarker)
	}, 10*time.Second, 50*time.Millisecond, "stderr written after startup was not logged")
}

// buildFixtureServer compiles the fixture server in the given mode to path.
func buildFixtureServer(t *testing.T, path string, mode string) {
	t.Helper()

	srcDir, err := filepath.Abs("testdata/fixtureserver")
	require.NoError(t, err, "resolving fixture server source dir")

	cmd := exec.Command("go", "build", "-ldflags", "-X main.mode="+mode, "-o", path, srcDir)
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "building fixture server in mode '%s':\n%s", mode, output)
}

// goroutineDump returns a stack dump of every running goroutine.
func goroutineDump(t *testing.T) string {
	t.Helper()

	buf := make([]byte, 1<<16)
	for {
		n := goruntime.Stack(buf, true)
		if n < len(buf) {
			return string(buf[:n])
		}

		// A full buffer means the dump was truncated, and a truncated dump
		// can hide the very frame a caller is looking for.
		buf = make([]byte, 2*len(buf))
	}
}

// newFixtureDaemon returns a daemon whose uvx runtime resolves to the fixture
// server built in the given mode.
func newFixtureDaemon(t *testing.T, mode string) fixtureDaemon {
	t.Helper()

	dir := t.TempDir()
	trigger := filepath.Join(dir, "trigger")

	// The daemon resolves the runtime binary by name, so the fixture is built
	// as 'uvx' into a directory placed ahead of the real PATH.
	binary := filepath.Join(dir, "uvx")
	if goruntime.GOOS == "windows" {
		binary += ".exe"
	}

	buildFixtureServer(t, binary, mode)

	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv(fixtureTriggerEnvVar, trigger)

	logs := &lockedBuffer{}
	logger := hclog.New(&hclog.LoggerOptions{Output: logs, Level: hclog.Trace})

	server := runtime.Server{
		ServerEntry: config.ServerEntry{
			Name:    "fixture",
			Package: "uvx::fixture@1.0.0",
			Tools:   []string{"tool"},
		},
	}

	deps, err := NewDependencies(logger, "localhost:0", []runtime.Server{server})
	require.NoError(t, err)

	d, err := NewDaemon(deps)
	require.NoError(t, err)
	t.Cleanup(d.closeAllClients)

	return fixtureDaemon{daemon: d, logs: logs, server: server, trigger: trigger}
}

// stderrReaderCount reports how many stderr reader goroutines are running
// across the whole process.
func stderrReaderCount(t *testing.T) int {
	t.Helper()

	return strings.Count(goroutineDump(t), stderrReaderFrame)
}

// skipIfShort skips an integration test that compiles and runs a fixture
// binary.
func skipIfShort(t *testing.T) {
	t.Helper()

	if testing.Short() {
		t.Skip("skipping MCP server process integration test in -short mode")
	}
}
