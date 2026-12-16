package plugin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hashicorp/go-hclog"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/types/known/emptypb"

	pluginv1 "github.com/mozilla-ai/mcpd-plugins-sdk-go/pkg/plugins/v1"

	"github.com/mozilla-ai/mcpd/internal/config"
	"github.com/mozilla-ai/mcpd/internal/files"
)

const (
	// defaultPluginStartTimeout is the maximum time to wait for a plugin process to start.
	defaultPluginStartTimeout = 10 * time.Second

	// defaultPluginCallTimeout is the maximum time to wait for a plugin RPC call.
	defaultPluginCallTimeout = 5 * time.Second

	// pluginGracefulStopTimeout is the time allowed for graceful plugin shutdown.
	pluginGracefulStopTimeout = 5 * time.Second

	// pluginExitGraceTimeout is the time to wait for a plugin process to exit
	// on its own, whether after a graceful Stop RPC in stop() or during
	// startPlugin, before it is force killed.
	pluginExitGraceTimeout = 2 * time.Second

	// pluginReapTimeout bounds the wait for cmd.Wait to return once a plugin
	// process has been force killed, in both stop() and startPlugin's
	// cleanup defer. cmd.Wait also waits on the stdout/stderr copy
	// goroutines, so a descendant that inherited either fd can hold it open
	// after the plugin process itself is dead; this timeout keeps that from
	// blocking cleanup forever.
	pluginReapTimeout = 2 * time.Second

	// pluginWaitDelay bounds how long cmd.Wait keeps the stdout/stderr copy
	// goroutines open after the plugin process has exited, or its start
	// context has been canceled, before os/exec force-closes the
	// underlying pipes so Wait can return. On the force-kill path it stays
	// longer than pluginReapTimeout so the reap timeout reports incomplete
	// cleanup before Wait can return the kill's ExitError.
	pluginWaitDelay = pluginReapTimeout + time.Second

	// socketPollInterval is how often to check if a socket is ready.
	socketPollInterval = 50 * time.Millisecond

	// socketDialTimeout is the timeout for individual socket dial attempts.
	socketDialTimeout = 100 * time.Millisecond

	// unixSocketIDRange is the range for unique socket file IDs.
	unixSocketIDRange = 1000000

	// maxUnixSocketPathLen is the longest unix socket path that mcpd accepts.
	// The macOS sun_path field holds 104 bytes, including the closing NUL.
	maxUnixSocketPathLen = 103

	// socketDirPattern is the os.MkdirTemp pattern for the plugin socket directory.
	socketDirPattern = "mcpd-plugins-*"

	// networkUnix is the network name for a Unix socket.
	networkUnix = "unix"

	// unixSchemePrefix is the gRPC target prefix for a Unix socket address.
	//
	// NOTE: The opaque form carries the path after the colon rather than in the authority,
	// which an address holding a Windows drive letter needs: an authority is parsed as
	// host and port, so the drive letter's colon makes the target unparseable.
	unixSchemePrefix = "unix:"
)

// errSocketPathTooLong is returned when a plugin socket path is longer than maxUnixSocketPathLen.
var errSocketPathTooLong = errors.New("plugin socket path is too long")

// Manager manages plugin processes and provides middleware for HTTP request/response processing.
// It starts plugins, maintains process control, and can force kill them at any time.
// Plugins can crash, hang or refuse to exit, so each runs as a separate process.
// A plugin runs as the same user as mcpd and is not otherwise contained.
// Use NewManager to create a Manager.
type Manager struct {
	logger       hclog.Logger
	config       *config.PluginConfig
	mu           sync.RWMutex
	plugins      map[string]*runningPlugin
	pipeline     *pipeline
	startTimeout time.Duration
	callTimeout  time.Duration

	// socketDir is the directory that holds this run's plugin sockets.
	// Guarded by mu.
	socketDir string

	// addressCounter is used to generate unique addresses for plugins.
	addressCounter atomic.Uint64
}

// runningPlugin tracks a plugin process and its gRPC connection.
type runningPlugin struct {
	logger   hclog.Logger
	cmd      *exec.Cmd
	conn     *grpc.ClientConn
	client   pluginv1.PluginClient
	instance *Instance
	address  string
	network  string
}

// NewManager creates a new plugin manager with the provided configuration.
func NewManager(logger hclog.Logger, cfg *config.PluginConfig) (*Manager, error) {
	if logger == nil || reflect.ValueOf(logger).IsNil() {
		return nil, fmt.Errorf("logger cannot be nil")
	}
	if cfg == nil {
		return nil, fmt.Errorf("plugin config cannot be nil")
	}

	// TODO: Extend Manager to accept options for timeouts.

	l := logger.Named("plugins")

	return &Manager{
		logger:       l,
		config:       cfg,
		plugins:      make(map[string]*runningPlugin),
		pipeline:     newPipeline(l),
		startTimeout: defaultPluginStartTimeout,
		callTimeout:  defaultPluginCallTimeout,
	}, nil
}

// StartPlugins discovers, starts, and registers all configured plugins.
// Returns an HTTP middleware function for request/response processing.
func (m *Manager) StartPlugins(ctx context.Context) (func(http.Handler) http.Handler, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	// Discover all executable binaries in plugins directory.
	pluginNames := m.config.PluginNamesDistinct()
	discovered, err := m.discoverPlugins(pluginNames)
	if err != nil {
		return nil, fmt.Errorf("error discovering plugins: %w", err)
	}
	if len(discovered) != len(pluginNames) {
		return nil, fmt.Errorf("missing configured plugins binaries")
	}

	m.logger.Info("discovered plugins", "count", len(discovered), "dir", m.config.Dir)

	// Start and register plugins for each category.
	for category, pluginEntries := range m.config.AllCategories() {
		for _, pluginEntry := range pluginEntries {
			// Find matching binary (this should always be fine).
			binaryPath, found := discovered[pluginEntry.Name]
			if !found {
				return nil, fmt.Errorf("plugin '%s' binary path not found", pluginEntry.Name)
			}

			// Start the plugin process.
			plg, err := m.startPlugin(ctx, pluginEntry.Name, binaryPath)
			if err != nil {
				return nil, fmt.Errorf("plugin '%s' failed to start: '%s': %w", pluginEntry.Name, binaryPath, err)
			}

			// Validate the plugin (check hashes match etc.).
			if err := plg.validate(ctx, pluginEntry); err != nil {
				return nil, errors.Join(
					fmt.Errorf("plugin '%s' validation error: %w", pluginEntry.Name, err),
					plg.stop(),
				)
			}

			m.logger.Info("plugin started", "name", pluginEntry.Name, "pid", plg.cmd.Process.Pid)

			// Set required flag if configured.
			if pluginEntry.Required != nil {
				plg.instance.SetRequired(*pluginEntry.Required)
			}

			// Set the flows for which plugin execution should be allowed.
			plg.instance.SetFlows(pluginEntry.FlowsDistinct())

			// Track the plugin in the manager.
			m.plugins[pluginEntry.Name] = plg

			// Register with pipeline.
			if err := m.pipeline.Register(category, plg.instance); err != nil {
				return nil, fmt.Errorf("plugin '%s' registration error:: %w", pluginEntry.Name, err)
			}

			m.logger.Info("plugin registered",
				"name", pluginEntry.Name,
				"category", category,
				"required", plg.instance.Required(),
			)
		}
	}

	// Return middleware function.
	return m.pipeline.Middleware(), nil
}

// StopPlugins stops all running plugins.
// Force kills any that don't stop gracefully within the timeout.
// Then it removes the plugin socket directory.
func (m *Manager) StopPlugins() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	var errs []error

	for name, plg := range m.plugins {
		if err := plg.stop(); err != nil {
			errs = append(errs, fmt.Errorf("error stopping plugin '%s': %w", name, err))
		}
	}

	// Clear the plugins map (remove all).
	m.plugins = make(map[string]*runningPlugin)

	m.removeSocketDir()

	if len(errs) != 0 {
		return fmt.Errorf("errors stopping plugins: %w", errors.Join(errs...))
	}

	return nil
}

// validate attempts to get plugin metadata and use the plugin entry config to validate it.
// For example if the commit hash is configured then ensure it matches the reported commit hash.
func (p *runningPlugin) validate(ctx context.Context, pluginEntry config.PluginEntry) error {
	metadata, err := p.client.GetMetadata(ctx, &emptypb.Empty{})
	if err != nil {
		return fmt.Errorf("failed to get metadata: %w", err)
	}

	// Return early if there's nothing to validate.
	if pluginEntry.CommitHash == nil || *pluginEntry.CommitHash == "" {
		return nil
	}

	// Return early if the commits match.
	if metadata.CommitHash == *pluginEntry.CommitHash {
		return nil
	}

	return fmt.Errorf("commit hash mismatch: expected %q, got %q", *pluginEntry.CommitHash, metadata.CommitHash)
}

// errPluginCleanupIncomplete is returned by stop() when the reap timeout
// expires or cmd.Wait gives up draining inherited stdout/stderr pipes.
// It is kept separate from a wrapped processExitErr because it describes a
// different failure: cleanup gave up, rather than the process itself
// exiting badly.
var errPluginCleanupIncomplete = errors.New("plugin process cleanup did not complete")

// stop gracefully stops a single plugin. It attempts graceful shutdown via
// RPC first, then waits for the process to exit, force killing its process
// group if it doesn't exit in time, and cleans up its resources either way.
// Returns errPluginCleanupIncomplete if reaping or draining inherited pipes
// times out, and a non-nil error for other unexpected failures.
func (p *runningPlugin) stop() error {
	if p == nil {
		return fmt.Errorf("plugin is nil")
	}

	// Clean up the unix socket no matter which path below returns.
	if p.network == networkUnix {
		defer func() {
			if err := os.Remove(p.address); err != nil && !os.IsNotExist(err) {
				p.logger.Debug("error removing unix socket", "error", err)
			}
		}()
	}

	// Attempt graceful shutdown via RPC.
	// Errors here are expected if the plugin already received SIGINT.
	stopCtx, cancel := context.WithTimeout(context.Background(), pluginGracefulStopTimeout)
	defer cancel()
	if _, err := p.client.Stop(stopCtx, &emptypb.Empty{}); err != nil {
		// Log at debug level - plugin may have already started shutting down from SIGINT.
		p.logger.Debug("stop RPC failed (may be expected during shutdown)", "error", err)
	}

	// Close gRPC connection.
	if err := p.conn.Close(); err != nil {
		p.logger.Debug("error closing gRPC connection", "error", err)
	}

	// Wait for the process to exit gracefully. Plugins are started with
	// setProcessGroup (process_unix.go), so once cmd.Wait returns below -
	// whether the process exited on its own or was force killed - anything
	// still running in its process group is also signaled, so a plugin
	// that spawned descendants doesn't leave them running after a normal
	// daemon shutdown.
	done := make(chan error, 1)
	go func() {
		done <- p.cmd.Wait()
	}()

	var (
		processExitErr    error
		killErr           error
		cleanupIncomplete bool
		forceKilled       bool
	)
	select {
	case processExitErr = <-done:
		// Process exited on its own within the grace period. Exiting does
		// not imply its process group is empty, so still signal it for any
		// descendant that isn't holding the pipes Wait just returned on.
		if err := killProcessGroup(p.cmd); err != nil && !errors.Is(err, os.ErrProcessDone) {
			p.logger.Warn("failed to kill plugin's process group after exit", "error", err)
			killErr = fmt.Errorf("failed to kill plugin's process group after exit: %w", err)
		}
	case <-time.After(pluginExitGraceTimeout):
		// Process didn't exit in time, force kill it (and anything left in
		// its process group) to unblock the wait below.
		p.logger.Warn("plugin didn't exit gracefully, force killing", "timeout", pluginExitGraceTimeout)
		forceKilled = true
		if err := killProcessGroup(p.cmd); err != nil && !errors.Is(err, os.ErrProcessDone) {
			// Record rather than return here: the rest of cleanup still
			// needs to run, and the process may still exit on its own even
			// though the kill failed.
			killErr = fmt.Errorf("failed to force kill stuck plugin process: %w", err)
		}
		// cmd.Wait() also waits for the stdout/stderr copy goroutines (Stdout
		// and Stderr are non-file hclog writers), so a descendant that
		// inherited either fd can hold Wait open after the plugin process
		// itself is dead. Bound this second wait too.
		select {
		case processExitErr = <-done:
		case <-time.After(pluginReapTimeout):
			cleanupIncomplete = true
			p.logger.Warn(
				"timed out waiting for killed plugin process to be reaped, a descendant may still hold its stdout/stderr open",
				"timeout",
				pluginReapTimeout,
			)
		}
	}

	if cleanupIncomplete || errors.Is(processExitErr, exec.ErrWaitDelay) {
		return errors.Join(killErr, errPluginCleanupIncomplete)
	}

	// Check if process exited cleanly.
	if processExitErr != nil {
		// Check for expected exit conditions during shutdown.
		if isExpectedShutdownError(processExitErr, forceKilled) {
			p.logger.Debug("plugin process exit", "status", processExitErr)
			return killErr
		}
		// Unexpected error - report it.
		return errors.Join(killErr, fmt.Errorf("plugin process exited with unexpected error: %w", processExitErr))
	}

	if killErr != nil {
		return killErr
	}

	p.logger.Debug("plugin stopped successfully")
	return nil
}

// isExpectedShutdownError reports whether an error from waiting on a plugin
// process is a normal part of shutting that plugin down.
//
// NOTE: forceKilled states that mcpd killed the process. A caller that killed
// the process must pass true, because the exit status mcpd then reads back is
// the kill rather than anything the plugin decided, and platforms disagree on
// what that status holds.
func isExpectedShutdownError(err error, forceKilled bool) bool {
	if err == nil {
		return true
	}

	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}

	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if forceKilled {
			return true
		}

		// The process ended on its own, so a clean exit is expected. So is a
		// signal, because an interrupt sent to the terminal reaches the
		// plugin as well as mcpd.
		return !exitErr.Exited() || exitErr.ExitCode() == 0
	}

	return false
}

// discoverPlugins scans the plugins directory for executable binaries that match the names of the configured plugins.
// Returns a map of plugin name to full binary path.
func (m *Manager) discoverPlugins(allowed map[string]struct{}) (map[string]string, error) {
	if len(allowed) == 0 {
		return nil, nil
	}

	plugins, err := files.DiscoverExecutablesWithPaths(m.config.Dir, allowed)
	if err != nil {
		return nil, fmt.Errorf("reading plugin directory %s: %w", m.config.Dir, err)
	}

	return plugins, nil
}

// ensureSocketDir returns this run's socket directory, creating it on first use.
//
// NOTE: The caller must hold mu.
func (m *Manager) ensureSocketDir() (string, error) {
	if m.socketDir != "" {
		return m.socketDir, nil
	}

	dir, err := files.SecureTempDir(os.TempDir(), socketDirPattern)
	if err != nil {
		return "", fmt.Errorf("could not prepare the plugin socket directory: %w", err)
	}

	if !files.VerifiesDirPrivacy {
		m.logger.Warn("cannot verify that the plugin socket directory is private on this platform",
			"dir", dir)
	}

	m.logger.Debug("created plugin socket directory", "dir", dir)
	m.socketDir = dir
	return dir, nil
}

// formatDialAddress formats the address for gRPC dialing based on network type.
func (m *Manager) formatDialAddress(network, address string) string {
	if network == networkUnix {
		return unixSchemePrefix + address
	}
	return address
}

// generateAddress returns a unique Unix socket address in dir for the plugin pluginName.
func (m *Manager) generateAddress(dir string, pluginName string) (addr, network string, err error) {
	addr, err = socketAddress(dir, pluginName, m.addressCounter.Add(1))
	if err != nil {
		return "", "", err
	}

	return addr, networkUnix, nil
}

// removeSocketDir removes the plugin socket directory and its contents.
// The next plugin start creates a new directory.
//
// NOTE: The caller must hold mu.
func (m *Manager) removeSocketDir() {
	if m.socketDir == "" {
		return
	}

	if err := os.RemoveAll(m.socketDir); err != nil {
		m.logger.Warn("failed to remove plugin socket directory", "dir", m.socketDir, "error", err)
	}
	m.socketDir = ""
}

// socketAddress returns the Unix socket address in dir for the plugin pluginName, numbered id.
// The file name starts with the plugin name, shortened or left out so the address fits
// maxUnixSocketPathLen.
// It returns errSocketPathTooLong when dir alone leaves no room for a socket file.
//
// NOTE: The address is always directly inside dir, whatever pluginName holds.
func socketAddress(dir string, pluginName string, id uint64) (string, error) {
	file := fmt.Sprintf("%d.sock", id%unixSocketIDRange)

	bare := filepath.Join(dir, file)
	if len(bare) > maxUnixSocketPathLen {
		return "", fmt.Errorf(
			"%w: '%s' is %d bytes, the limit is %d bytes: set TMPDIR to a shorter directory",
			errSocketPathTooLong,
			bare,
			len(bare),
			maxUnixSocketPathLen,
		)
	}

	// Shorten the name until the whole address fits, so the limit is checked on what is returned.
	name := strings.ReplaceAll(filepath.Base(pluginName), " ", "-")
	for name != "" {
		addr := filepath.Join(dir, name+"-"+file)
		if len(addr) <= maxUnixSocketPathLen {
			return addr, nil
		}

		// Cutting bytes can split a rune, so drop the partial one.
		name = strings.ToValidUTF8(name[:len(name)-1], "")
	}

	return bare, nil
}

// startPlugin launches a plugin binary, connects to it, and returns a Plugin instance.
// The manager maintains control of the process and can kill it at any time.
//
// NOTE: The caller must hold mu.
func (m *Manager) startPlugin(ctx context.Context, name string, binaryPath string) (*runningPlugin, error) {
	// Create logger per plugin.
	l := m.logger.Named(name)
	l.Info("starting plugin", "path", binaryPath)

	dir, err := m.ensureSocketDir()
	if err != nil {
		return nil, err
	}

	address, network, err := m.generateAddress(dir, name)
	if err != nil {
		return nil, err
	}
	l.Debug("transport selected", "network", network, "address", address)

	cmd := exec.CommandContext(ctx, binaryPath, "--address", address, "--network", network)

	// exec.CommandContext's default Cancel only kills the direct process.
	// Set it before Start so a canceled ctx (e.g. a signal-driven daemon
	// shutdown) uses the same kill policy as an explicit stop(): the whole
	// process group, not just the plugin binary itself.
	cmd.Cancel = func() error { return killProcessGroup(cmd) }

	// Run the plugin in its own process group so cleanup can also terminate
	// descendants that remain in that group, not just the direct child.
	setProcessGroup(cmd)

	// Once the process has exited (or ctx has been canceled), give the
	// stdout/stderr copy goroutines pluginWaitDelay to drain before os/exec
	// force-closes the underlying pipes so Wait can return. Without this, a
	// descendant that inherited either fd can hold Wait open indefinitely.
	cmd.WaitDelay = pluginWaitDelay

	// Use plugin specific logger to configure stdio and stderr for the plugin to emit logs.
	stdWriter := func() io.Writer {
		return l.StandardWriter(&hclog.StandardLoggerOptions{
			InferLevels: true,
		})
	}
	cmd.Stdout = stdWriter()
	cmd.Stderr = stdWriter()

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("failed to start process: %w", err)
	}

	l.Debug("plugin process started", "pid", cmd.Process.Pid, "address", address)

	// success is set just before the only successful return below. Until
	// then, this defer is the single cleanup path for every failure branch
	// in the rest of this function: it kills the process we just spawned,
	// closes conn if one was opened, and removes the unix socket file.
	//
	// This matters because a failure here is unrecoverable by any other
	// means: StartPlugins returns as soon as startPlugin returns an error,
	// without ever adding the plugin to m.plugins. StopPlugins (and the
	// daemon's shutdown path) only ever iterates m.plugins, so a plugin
	// that leaks here is never seen again - it outlives the daemon.
	var (
		success bool
		conn    *grpc.ClientConn
	)
	defer func() {
		if success {
			return
		}
		// Close the connection before mcpd reaps the plugin, so gRPC cannot
		// redial a socket that is about to be removed.
		if conn != nil {
			if closeErr := conn.Close(); closeErr != nil {
				l.Warn("failed to close plugin connection", "error", closeErr)
			}
		}
		if killErr := killProcessGroup(cmd); killErr != nil && !errors.Is(killErr, os.ErrProcessDone) {
			l.Warn("failed to kill plugin process", "error", killErr)
		}
		// cmd.Wait() also waits for the stdout/stderr copy goroutines (Stdout
		// and Stderr are non-file hclog writers), so a descendant that
		// inherited either fd can hold Wait open after the process itself
		// has been killed. Bound the wait so a stuck descendant cannot leave
		// startPlugin (and its caller) blocked forever.
		waitDone := make(chan error, 1)
		go func() { waitDone <- cmd.Wait() }()
		// The kill above ended the process, so mcpd owns whatever status it left.
		const forceKilled = true
		select {
		case waitErr := <-waitDone:
			// The kill above means the exit status cannot say whether the
			// plugin itself failed, so record it either way: a plugin that
			// died during startup carries its reason here.
			switch {
			case waitErr == nil, errors.Is(waitErr, os.ErrProcessDone):
			case isExpectedShutdownError(waitErr, forceKilled):
				l.Debug("plugin process exit", "status", waitErr)
			default:
				l.Warn("failed to reap plugin process", "error", waitErr)
			}
		case <-time.After(pluginReapTimeout):
			l.Warn("timed out waiting to reap plugin process, a descendant may still hold its stdout/stderr open")
		}
		if network == networkUnix {
			if rmErr := os.Remove(address); rmErr != nil && !os.IsNotExist(rmErr) {
				l.Warn("failed to remove plugin socket", "error", rmErr)
			}
		}
	}()

	dialCtx, cancel := context.WithTimeout(ctx, m.startTimeout)
	defer cancel()

	dialAddr := m.formatDialAddress(network, address)

	// The readiness probe and every gRPC connection use this dialer, so mcpd checks the user of
	// the listening process on each connection. Plugins all run as that user, so the check
	// separates mcpd from other users and not one plugin from another.
	dialer := newPeerDialer(l, address)

	if err := m.waitForSocket(dialCtx, dialer.dial); err != nil {
		if errors.Is(err, errPeerIdentity) {
			return nil, err
		}
		return nil, fmt.Errorf("plugin didn't start in time: %w", err)
	}

	conn, err = grpc.NewClient(dialAddr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(dialer.contextDialer),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to plugin: %w", err)
	}

	client := pluginv1.NewPluginClient(conn)

	adapter, err := NewGRPCAdapter(client, m.callTimeout)
	if err != nil {
		return nil, fmt.Errorf("error creating gRPC adapter: %w", err)
	}

	// Configure the plugin before checking its readiness.
	configCtx, configCancel := context.WithTimeout(ctx, m.callTimeout)
	defer configCancel()

	// TODO: Pass any supplied config (loaded from secrets.*.toml).

	if err := adapter.Configure(configCtx, nil); err != nil {
		return nil, fmt.Errorf("error configuring plugin: %w", err)
	}

	// Check if plugin is ready to handle requests before we return the plugin.
	readyCtx, readyCancel := context.WithTimeout(ctx, m.callTimeout)
	defer readyCancel()
	if err := adapter.CheckReady(readyCtx); err != nil {
		return nil, fmt.Errorf("plugin not ready: %w", err)
	}

	success = true
	return &runningPlugin{
		logger: l,
		cmd:    cmd,
		conn:   conn,
		client: client,
		instance: &Instance{
			Plugin: adapter,
			name:   name,
		},
		address: address,
		network: network,
	}, nil
}

// waitForSocket calls dial until a connection succeeds or the context ends.
// It returns at once if dial returns an error that wraps errPeerIdentity.
func (m *Manager) waitForSocket(ctx context.Context, dial func(context.Context) (net.Conn, error)) error {
	ticker := time.NewTicker(socketPollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			attemptCtx, cancel := context.WithTimeout(ctx, socketDialTimeout)
			conn, err := dial(attemptCtx)
			cancel()
			if err == nil {
				_ = conn.Close()
				return nil
			}
			if errors.Is(err, errPeerIdentity) {
				return err
			}
		}
	}
}
