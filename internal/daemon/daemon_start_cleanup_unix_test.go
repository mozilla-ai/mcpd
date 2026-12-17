//go:build unix

package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/hashicorp/go-hclog"
	"github.com/stretchr/testify/require"

	"github.com/mozilla-ai/mcpd/internal/config"
	"github.com/mozilla-ai/mcpd/internal/domain"
	"github.com/mozilla-ai/mcpd/internal/runtime"
)

// The tests in this file spawn a real child process.
// They use a unix build tag, as in internal/plugin/manager_startplugin_cleanup_unix_test.go,
// rather than a runtime skip. Neither calls t.Parallel: t.Setenv forbids it.

func TestDaemon_StartMCPServer_FailedInitializeStopsProcess(t *testing.T) {
	// Not parallel: t.Setenv changes the process environment.

	dir := t.TempDir()
	exitMarker := filepath.Join(dir, "exited")
	// sleep keeps stdout open and never answers, so the init deadline is what fails the start.
	// The shell stays in front of sleep: exec would discard the trap, and Close signals this process.
	installFakeUvx(t, failedUvxScript(exitMarker))

	d := newStartTestDaemon(t, "silent", "localhost:8085")
	d.clientInitTimeout = time.Second

	server := d.runtimeServers[0]
	err := d.startMCPServer(context.Background(), server)
	require.ErrorContains(t, err, "error initializing MCP client: 'silent'")
	require.ErrorContains(t, err, "context deadline exceeded")
	require.Empty(t, d.clientManager.List())

	require.Eventually(t, func() bool {
		_, statErr := os.Stat(exitMarker)
		return statErr == nil
	}, 5*time.Second, 20*time.Millisecond, "a failed start must stop the child")

	// (*Daemon).startMCPServer.func matches the anonymous stderr-reader closure.
	// Extracting that closure into a named method would make this pass with the reader still spinning.
	require.Eventually(t, func() bool {
		buf := make([]byte, 1<<20)
		n := goruntime.Stack(buf, true)
		if n >= len(buf) {
			// A truncated dump would look like the goroutine is gone. Fail on the test goroutine below.
			return false
		}
		return !strings.Contains(string(buf[:n]), "(*Daemon).startMCPServer.func")
	}, 5*time.Second, 50*time.Millisecond, "the stderr reader must finish once the stream ends")

	buf := make([]byte, 1<<20)
	n := goruntime.Stack(buf, true)
	require.Less(t, n, len(buf))
}

func TestDaemon_StartMCPServer_HealthyServerSurvives(t *testing.T) {
	// Not parallel: t.Setenv changes the process environment.
	// A server that starts successfully must NOT be killed by the cleanup defer.

	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	installFakeUvx(t, healthyUvxScript(pidFile))

	d := newStartTestDaemon(t, "healthy", "localhost:8086")
	server := d.runtimeServers[0]

	err := d.startMCPServer(context.Background(), server)
	require.NoError(t, err)
	require.ElementsMatch(t, []domain.ServerName{server.Name()}, d.clientManager.List())

	pid := readPidFile(t, pidFile)
	process, err := os.FindProcess(pid)
	require.NoError(t, err)
	require.NoError(t, process.Signal(syscall.Signal(0)),
		"a healthy server must still be running after startMCPServer returns")
}

// failedUvxScript never writes a handshake response. Close sends SIGTERM to this process,
// the trap records the exit, and the sleeper is killed so the test leaves no child behind.
// exec is not used: it would replace the shell and the trap would not run.
func failedUvxScript(exitMarker string) string {
	return fmt.Sprintf(`#!/bin/sh
marker='%s'
child=0
trap 'touch "$marker"; if [ "$child" -ne 0 ]; then kill "$child" 2>/dev/null; fi; exit 0' TERM INT
sleep 60 &
child=$!
wait "$child"
`, exitMarker)
}

// healthyUvxScript answers the one handshake request the client sends, then stays alive.
// The current client probes with server/discover before it falls back to initialize.
func healthyUvxScript(pidFile string) string {
	return fmt.Sprintf(`#!/bin/sh
echo $$ > '%s'
IFS= read -r line || exit 1
id=$(printf '%%s\n' "$line" | sed -n 's/.*"id":\([0-9][0-9]*\).*/\1/p')
[ -n "$id" ] || exit 1
case "$line" in
*'"method":"initialize"'*)
  result='{"protocolVersion":"2025-11-25","capabilities":{},"serverInfo":{"name":"fake","version":"1.0.0"}}'
  ;;
*)
  result='{"supportedVersions":["2026-07-28"],"capabilities":{}}'
  ;;
esac
printf '%%s\n' "{\"jsonrpc\":\"2.0\",\"id\":$id,\"result\":$result}"
exec sleep 60
`, pidFile)
}

func installFakeUvx(t *testing.T, script string) {
	t.Helper()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "uvx"), []byte(script), 0o700))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// newStartTestDaemon returns a Daemon configured with a single server that logs to a null logger.
// A cleanup calls closeAllClients, which waits on the child process of every registered client.
func newStartTestDaemon(t *testing.T, name string, addr string) *Daemon {
	t.Helper()

	server := runtime.Server{
		ServerEntry: config.ServerEntry{
			Name:    name,
			Package: "uvx::" + name + "@1.0.0",
			Tools:   []string{"tool"},
		},
	}
	deps, err := NewDependencies(hclog.NewNullLogger(), addr, []runtime.Server{server})
	require.NoError(t, err)
	d, err := NewDaemon(deps)
	require.NoError(t, err)
	t.Cleanup(d.closeAllClients)
	return d
}

func readPidFile(t *testing.T, pidFile string) int {
	t.Helper()

	data, err := os.ReadFile(pidFile)
	require.NoError(t, err)
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	require.NoError(t, err)
	return pid
}
