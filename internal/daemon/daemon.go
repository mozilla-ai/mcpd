package daemon

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/go-hclog"
	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/client/transport"
	"github.com/mark3labs/mcp-go/mcp"
	"golang.org/x/sync/errgroup"

	"github.com/mozilla-ai/mcpd/internal/cmd"
	"github.com/mozilla-ai/mcpd/internal/contracts"
	"github.com/mozilla-ai/mcpd/internal/domain"
	"github.com/mozilla-ai/mcpd/internal/plugin"
	"github.com/mozilla-ai/mcpd/internal/runtime"
)

// errStopTimeout reports that a stop abandoned its wait before the server process exited.
// NOTE: A caller that receives this must treat the process as possibly still running.
var errStopTimeout = errors.New("the process may still be running")

// Daemon manages MCP server lifecycles, client connections, and health monitoring.
// It should only be created using NewDaemon to ensure proper initialization.
type Daemon struct {
	apiServer         *APIServer
	logger            hclog.Logger
	clientManager     contracts.MCPClientAccessor
	healthTracker     contracts.MCPHealthMonitor
	supportedRuntimes map[runtime.Runtime]struct{}
	runtimeServersMu  sync.RWMutex
	runtimeServers    []runtime.Server
	reloadMu          sync.Mutex
	pluginManager     *plugin.Manager

	// draining records the servers whose client close has not finished.
	draining drainingClients

	// clientInitTimeout is the time allowed for MCP servers to initialize.
	clientInitTimeout time.Duration

	// clientShutdownTimeout is the time allowed for MCP servers to shut down.
	clientShutdownTimeout time.Duration

	// clientHealthCheckTimeout is the time allowed for an MCP server to respond to a health check (ping).
	clientHealthCheckTimeout time.Duration

	// clientHealthCheckInterval is the time interval between MCP server health checks (pings).
	clientHealthCheckInterval time.Duration
}

// drainingClients records the servers whose client close has not finished.
// The zero value is ready to use.
// NOTE: A server in the set may still own a running process, so a replacement must not start.
type drainingClients struct {
	mu    sync.Mutex
	names map[string]struct{}
}

// add records that the client for name has started closing.
func (c *drainingClients) add(name domain.ServerName) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.names == nil {
		c.names = make(map[string]struct{})
	}

	c.names[name.Key()] = struct{}{}
}

// has reports whether the client for name has not finished closing.
func (c *drainingClients) has(name domain.ServerName) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	_, ok := c.names[name.Key()]

	return ok
}

// remove records that the client for name has finished closing.
func (c *drainingClients) remove(name domain.ServerName) {
	c.mu.Lock()
	defer c.mu.Unlock()

	delete(c.names, name.Key())
}

// hclogSlogHandler routes slog records to an hclog.Logger, so components that
// accept a *slog.Logger emit through the daemon's hclog logger with consistent
// levels and naming.
type hclogSlogHandler struct {
	logger hclog.Logger
	// attrs holds group-qualified key/value pairs accumulated via WithAttrs.
	attrs []any
	// groups holds the open group names used to qualify subsequent attribute keys.
	groups []string
}

// newHclogSlogHandler returns a slog.Handler backed by the given hclog.Logger.
func newHclogSlogHandler(logger hclog.Logger) *hclogSlogHandler {
	return &hclogSlogHandler{logger: logger}
}

// Enabled reports whether a record at the given level would be logged.
func (h *hclogSlogHandler) Enabled(_ context.Context, level slog.Level) bool {
	return slogToHclogLevel(level) >= h.logger.GetLevel()
}

// Handle forwards the record to the underlying hclog.Logger.
func (h *hclogSlogHandler) Handle(_ context.Context, r slog.Record) error {
	args := make([]any, 0, len(h.attrs)+r.NumAttrs()*2)
	args = append(args, h.attrs...)
	r.Attrs(func(a slog.Attr) bool {
		args = append(args, h.qualify(a.Key), a.Value.Resolve().Any())
		return true
	})
	h.logger.Log(slogToHclogLevel(r.Level), r.Message, args...)
	return nil
}

// WithAttrs returns a handler that prepends the given attributes to every record.
func (h *hclogSlogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	merged := slices.Clone(h.attrs)
	for _, a := range attrs {
		merged = append(merged, h.qualify(a.Key), a.Value.Resolve().Any())
	}
	return &hclogSlogHandler{logger: h.logger, attrs: merged, groups: h.groups}
}

// WithGroup returns a handler that qualifies subsequent attribute keys with name.
func (h *hclogSlogHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	return &hclogSlogHandler{logger: h.logger, attrs: h.attrs, groups: append(slices.Clone(h.groups), name)}
}

// qualify prefixes an attribute key with the open groups, dot-separated, per slog convention.
func (h *hclogSlogHandler) qualify(key string) string {
	if len(h.groups) == 0 {
		return key
	}
	return strings.Join(h.groups, ".") + "." + key
}

// slogToHclogLevel maps an slog level onto the nearest hclog level.
func slogToHclogLevel(level slog.Level) hclog.Level {
	switch {
	case level >= slog.LevelError:
		return hclog.Error
	case level >= slog.LevelWarn:
		return hclog.Warn
	case level >= slog.LevelInfo:
		return hclog.Info
	default:
		return hclog.Debug
	}
}

// NewDaemon creates a new Daemon instance with proper initialization.
// Use this function instead of directly creating a Daemon struct.
func NewDaemon(deps Dependencies, opt ...Option) (*Daemon, error) {
	if err := deps.Validate(); err != nil {
		return nil, fmt.Errorf("invalid daemon dependencies: %w", err)
	}

	// Ensure we always start with defaults and apply user options on top.
	opts, err := NewOptions(opt...)
	if err != nil {
		return nil, fmt.Errorf("invalid options: %w", err)
	}

	var serverNames []domain.ServerName // Track server names for server health tracker creation.
	var validateErrs error
	for _, srv := range deps.RuntimeServers {
		serverNames = append(serverNames, srv.Name())
		// Validate the config since the daemon will be required to start MCP servers using it.
		if err := srv.Validate(); err != nil {
			validateErrs = errors.Join(
				validateErrs,
				fmt.Errorf("invalid server configuration '%s': %w", srv.Name(), err),
			)
		}
	}
	if validateErrs != nil {
		// NOTE: Include a line break in the output to improve readability of the validation errors.
		return nil, errors.Join(fmt.Errorf("invalid runtime configuration"), validateErrs)
	}

	healthTracker := NewHealthTracker(serverNames)
	clientManager := NewClientManager()
	apiDeps, err := NewAPIDependencies(
		deps.Logger,
		clientManager,
		healthTracker,
		deps.APIAddr,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create API dependencies: %w", err)
	}

	// Initialize plugin manager if config and directory are provided.
	var pluginManager *plugin.Manager
	apiOptions := opts.APIOptions
	if opts.PluginConfig != nil && opts.PluginConfig.Dir != "" {
		pluginManager, err = plugin.NewManager(deps.Logger, opts.PluginConfig)
		if err != nil {
			return nil, fmt.Errorf("failed to create plugin manager: %w", err)
		}

		// Create middleware provider closure that will start plugins lazily.
		middlewareProvider := func(ctx context.Context) (func(http.Handler) http.Handler, error) {
			return pluginManager.StartPlugins(ctx)
		}

		apiOptions = append(apiOptions, WithMiddlewareProvider(middlewareProvider))
	}

	apiServer, err := NewAPIServer(apiDeps, apiOptions...)
	if err != nil {
		return nil, fmt.Errorf("failed to create daemon API server: %w", err)
	}

	return &Daemon{
		logger:                    deps.Logger.Named("daemon"),
		clientManager:             clientManager,
		healthTracker:             healthTracker,
		apiServer:                 apiServer,
		supportedRuntimes:         runtime.DefaultSupportedRuntimes(),
		runtimeServers:            slices.Clone(deps.RuntimeServers),
		pluginManager:             pluginManager,
		clientInitTimeout:         opts.ClientInitTimeout,
		clientShutdownTimeout:     opts.ClientShutdownTimeout,
		clientHealthCheckTimeout:  opts.ClientHealthCheckTimeout,
		clientHealthCheckInterval: opts.ClientHealthCheckInterval,
	}, nil
}

// StartAndManage is a long-running method that starts configured MCP servers, and the API.
// It launches regular health checks on the MCP servers, with statuses visible via API routes.
func (d *Daemon) StartAndManage(ctx context.Context) error {
	// Handle clean-up.
	defer d.closeAllClients()
	defer d.stopPlugins()

	// Launch servers
	if err := d.startMCPServers(ctx); err != nil {
		return err
	}

	// Run API and regular health checks.
	runGroup, runGroupCtx := errgroup.WithContext(ctx)
	runGroup.Go(func() error { return d.apiServer.Start(runGroupCtx) })
	runGroup.Go(func() error {
		return d.healthCheckLoop(runGroupCtx, d.clientHealthCheckInterval, d.clientHealthCheckTimeout)
	})

	return runGroup.Wait()
}

// getRuntimeServers returns a snapshot of the daemon's current runtime servers.
func (d *Daemon) getRuntimeServers() []runtime.Server {
	d.runtimeServersMu.RLock()
	defer d.runtimeServersMu.RUnlock()

	return slices.Clone(d.runtimeServers)
}

// setRuntimeServers atomically replaces the daemon's stored runtime servers.
func (d *Daemon) setRuntimeServers(servers []runtime.Server) {
	d.runtimeServersMu.Lock()
	defer d.runtimeServersMu.Unlock()

	d.runtimeServers = slices.Clone(servers)
}

// startMCPServers launches every runtime server concurrently.
// It returns a combined error containing one entry per failed launch
// (nil if all servers start successfully).
func (d *Daemon) startMCPServers(ctx context.Context) error {
	servers := d.getRuntimeServers()
	errs := make([]error, 0, len(servers))
	var mu sync.Mutex

	// NOTE: This join must not derive a context. startMCPServer hands the context it
	// receives to goroutines that outlive startup, and a derived one is canceled here.
	var wg sync.WaitGroup

	for _, s := range servers {
		wg.Add(1)
		go func() {
			defer wg.Done()

			if err := d.startMCPServer(ctx, s); err != nil {
				mu.Lock()
				errs = append(errs, fmt.Errorf("%s: %w", s.Name(), err))
				mu.Unlock()
			}
		}()
	}

	wg.Wait()
	if len(errs) > 0 {
		return errors.Join(errs...)
	}

	return nil
}

// startMCPServer starts a single MCP server and registers it with the daemon.
// It validates that the server has tools and a supported runtime before initializing.
func (d *Daemon) startMCPServer(ctx context.Context, server runtime.Server) error {
	// Validate that the server has tools configured.
	if len(server.Tools) == 0 {
		return fmt.Errorf(
			"server '%s' has no tools configured - MCP servers require at least one tool to function",
			server.Name(),
		)
	}

	runtimeBinary := server.Runtime()
	if _, supported := d.supportedRuntimes[runtime.Runtime(runtimeBinary)]; !supported {
		return fmt.Errorf(
			"unsupported runtime/repository '%s' for MCP server daemon '%s'",
			runtimeBinary,
			server.Name(),
		)
	}

	logger := d.logger.Named("mcp").Named(server.Name().String())

	pkg := server.PackageName()
	ver := server.PackageVersion()
	var args []string
	var environ []string

	// Handle runtime-specific setup
	switch runtime.Runtime(runtimeBinary) {
	case runtime.Docker:
		// Format the Docker package and version
		packageNameAndVersion := fmt.Sprintf("%s:%s", pkg, ver)

		// Docker requires special handling for volumes and environment variables
		args = []string{"run", "-i", "--rm", "--network", "host"}

		// Add volumes before environment variables.
		for _, vol := range server.SafeVolumes() {
			args = append(args, "--volume", vol.String())
		}

		// Docker supplies the environment variables via args (-e), so
		// we don't use the server.SafeEnv() as this ensures least privilege.
		for _, env := range server.SafeEnvIsolated() {
			args = append(args, append([]string{"-e"}, env)...)
		}

		// Add the image name
		args = append(args, packageNameAndVersion)
	case runtime.NPX:
		// NPX requires '-y' before the package name
		args = append(args, "-y")
		fallthrough
	default:
		// Default case (UVX and others)
		packageNameAndVersion := fmt.Sprintf("%s@%s", pkg, ver)
		args = append(args, packageNameAndVersion)
		environ = server.SafeEnv()
	}

	args = append(args, server.SafeArgs()...)

	logger.Debug("attempting to start server", "binary", runtimeBinary)

	mcpLogger := slog.New(newHclogSlogHandler(logger.Named("transport")))
	stdioClient, err := client.NewStdioMCPClientWithOptions(
		runtimeBinary,
		environ,
		args,
		transport.WithCommandLogger(mcpLogger),
	)
	if err != nil {
		return fmt.Errorf("error starting MCP server: '%s': %w", server.Name(), err)
	}

	logger.Info("Started")

	// A server that does not finish initializing is never added to the client manager,
	// so nothing else will close its client.
	registered := false
	defer func() {
		if !registered {
			if !d.closeClientWithTimeout(server.Name(), stdioClient, d.clientShutdownTimeout) {
				logger.Warn("Timed out closing client after a failed start - process may be leaked")
			}
		}
	}()

	// Get stderr reader
	stderr, ok := client.GetStderr(stdioClient)
	if !ok {
		return fmt.Errorf("failed to get stderr from new MCP client: '%s'", server.Name())
	}

	// Pipe stderr to logger and terminal
	go func(ctx context.Context, logger hclog.Logger, stderr io.Reader) {
		reader := bufio.NewReader(stderr)
		for {
			select {
			case <-ctx.Done():
				return
			default:
				line, err := reader.ReadString('\n')
				if ctx.Err() != nil {
					// The daemon is shutting down. The line already read is still
					// worth logging, unlike the I/O error that comes with it.
					parseAndLogMCPMessage(logger, line)

					return
				}
				if err != nil && !errors.Is(err, io.EOF) {
					logger.Error("Error reading stderr", "error", err)
					return
				}

				// A final line without a trailing newline arrives alongside the EOF,
				// so it is logged before the loop ends.
				parseAndLogMCPMessage(logger, line)

				// NOTE: The reader returns EOF without blocking once the stream is
				// done, so the loop would spin rather than park.
				if errors.Is(err, io.EOF) {
					return
				}
			}
		}
	}(ctx, logger, stderr)

	initializeCtx, cancel := context.WithTimeout(ctx, d.clientInitTimeout)
	defer cancel()

	// 'Initialize' the MCP server.
	initResult, err := stdioClient.Initialize(
		initializeCtx,
		mcp.InitializeRequest{
			Params: mcp.InitializeParams{
				ProtocolVersion: mcp.LATEST_PROTOCOL_VERSION,
				ClientInfo:      mcp.Implementation{Name: cmd.AppName(), Version: cmd.Version()},
			},
		})
	if err != nil {
		return fmt.Errorf("error initializing MCP client: '%s': %w", server.Name(), err)
	}

	logger.Info(
		"Initialized",
		"package", pkg,
		"version", ver,
		"server-name", initResult.ServerInfo.Name,
		"server-version", initResult.ServerInfo.Version,
	)

	// Store and track the client.
	d.clientManager.Add(server.Name(), stdioClient, server.AllowedTools())
	d.healthTracker.Add(server.Name())
	registered = true

	logger.Info("Ready!")

	return nil
}

// healthCheckLoop performs health checks (pings) on all servers.
// Will repeat at the specified interval until the supplied context is cancelled.
func (d *Daemon) healthCheckLoop(ctx context.Context, interval time.Duration, maxTimeout time.Duration) error {
	d.logger.Info("Starting health check loop", "interval", interval, "timeout", maxTimeout)

	// Bootstrap health monitoring before starting the loop.
	if err := d.pingAllServers(ctx, maxTimeout); err != nil {
		return err
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	// Start the loop that pings all servers each time the timer ticks,
	// continues until the context is cancelled.
	for {
		select {
		case <-ctx.Done():
			d.logger.Info("Stopping health check loop")
			return ctx.Err()
		case <-ticker.C:
			err := d.pingAllServers(ctx, maxTimeout)
			if err != nil {
				d.logger.Error("Error pinging all servers", "error", err)
			}
		}
	}
}

// pingServer attempts to ping a named registered MCP server and updates the MCPHealthMonitor with the result.
func (d *Daemon) pingServer(ctx context.Context, name domain.ServerName) error {
	// Early exit if context is already cancelled.
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}

	c, ok := d.clientManager.Client(name)
	if !ok {
		return fmt.Errorf("server '%s' not found", name)
	}

	start := time.Now()
	err := c.Ping(ctx)
	duration := time.Since(start)

	var status domain.HealthStatus
	var latency *time.Duration

	switch {
	case err == nil:
		status = domain.HealthStatusOK
		latency = &duration
		d.logger.Debug("Ping successful", "server", name, "latency", duration)
	case errors.Is(err, context.DeadlineExceeded):
		status = domain.HealthStatusTimeout
		d.logger.Error("Ping timed out", "server", name, "error", err)
	case errors.Is(err, context.Canceled):
		status = domain.HealthStatusTimeout
		d.logger.Warn("Ping context canceled", "server", name)
	default:
		status = domain.HealthStatusUnreachable
		d.logger.Error("Ping unreachable", "server", name, "error", err)
	}

	if updateErr := d.healthTracker.Update(name, status, latency); updateErr != nil {
		d.logger.Error("Failed to record health", "server", name, "error", updateErr)
		return updateErr
	}

	return nil
}

// pingAllServers attempts to ping all registered MCP servers and updates the MCPHealthMonitor with the results.
func (d *Daemon) pingAllServers(ctx context.Context, maxTimeout time.Duration) error {
	// Early exit if context is already cancelled.
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}

	// Ensure the maximum timeout is set (will be lower, if the context has less time left on it already).
	timeoutCtx, timeoutCancel := context.WithTimeout(ctx, maxTimeout)
	defer timeoutCancel()

	g, gCtx := errgroup.WithContext(timeoutCtx)
	mu := sync.Mutex{}
	clients := d.clientManager.List()
	errs := make([]error, 0, len(clients))

	for _, name := range clients {
		name := name
		g.Go(func() error {
			if err := d.pingServer(gCtx, name); err != nil {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
			}
			// Since errors are collected, return nil to prevent context cancellation.
			return nil
		})
	}

	// Wait for all pings to complete, but allow interruption if parent context is cancelled.
	// This prevents the daemon from hanging during shutdown if a ping is stuck in uninterruptible I/O.
	done := make(chan struct{})
	go func() {
		_ = g.Wait()
		close(done)
	}()

	select {
	case <-done:
		// All pings completed normally.
		if len(errs) > 0 {
			return errors.Join(errs...)
		}
		return nil
	case <-ctx.Done():
		// Parent context cancelled (shutdown), return immediately without waiting for pings to complete.
		// Any stuck pings will eventually time out or be cleaned up when the process exits.
		d.logger.Warn("Ping operation interrupted due to context cancellation, some pings may not have completed")
		return ctx.Err()
	}
}

// IsValidAddr returns an error if the address is not a valid "host:port" string.
func IsValidAddr(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid address format: %w", err)
	}

	if port == "" {
		return fmt.Errorf("address missing port")
	}

	// Try parsing port as a number
	if _, err := strconv.Atoi(port); err != nil {
		// Try looking up the named port
		if _, err := net.LookupPort("tcp", port); err != nil {
			return fmt.Errorf("invalid address port: %s", port)
		}
	}

	_ = host // it's ok to accept an empty host (listens on all interfaces)

	return nil
}

// parseAndLogMCPMessage parses a log line from the MCP server's stderr and logs it with the corresponding level.
func parseAndLogMCPMessage(logger hclog.Logger, line string) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return
	}

	// TODO: This format may change based on the runtime that spawned the MCP Server.
	// Attempt to parse the log format: LEVEL:LOGGER:MESSAGE.
	parts := strings.SplitN(trimmed, ":", 3)

	if len(parts) < 2 {
		logger.Info(trimmed)
		return
	}

	lvl := normalizeLogLevel(parts[0])
	message := parts[len(parts)-1]

	if lvl == hclog.NoLevel {
		logger.Info(trimmed)
		return
	}

	if lvl >= logger.GetLevel() {
		// The level is valid and at or above our logger's configured level.
		logger.Log(lvl, message)
	}

	// Either no logging (off) or a level we're not configured to log at.
}

func normalizeLogLevel(level string) hclog.Level {
	level = strings.TrimSpace(strings.ToLower(level))

	switch level {
	case "warning":
		return hclog.Warn // Normalize to warn
	case "fatal", "critical":
		return hclog.Error // Normalize to error
	default:
		return hclog.LevelFromString(level)
	}
}

// serversByNameKey indexes servers by their name's key, so two configurations can be compared without
// regard to case. Each server keeps the name it was configured with.
func serversByNameKey(servers []runtime.Server) map[string]*runtime.Server {
	indexed := make(map[string]*runtime.Server, len(servers))

	for _, srv := range servers {
		indexed[srv.Name().Key()] = &srv
	}

	return indexed
}

// closeAllClients gracefully closes all managed clients with individual timeouts.
// It closes all clients concurrently and waits for all to complete or timeout.
func (d *Daemon) closeAllClients() {
	d.logger.Info("Shutting down MCP servers and client connections")

	clients := d.clientManager.List()
	if len(clients) == 0 {
		return
	}

	var wg sync.WaitGroup
	timeout := d.clientShutdownTimeout

	// Start closing all clients concurrently
	for _, n := range clients {
		name := n
		c, ok := d.clientManager.Client(name)
		if !ok {
			continue
		}

		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = d.closeClientWithTimeout(name, c, timeout) // Ignore return value - leaks are acceptable during shutdown
		}()
	}

	wg.Wait()
}

// closeClientWithTimeout closes a single client with a timeout.
// Returns true if the client closed successfully, false if it timed out.
func (d *Daemon) closeClientWithTimeout(name domain.ServerName, c client.MCPClient, timeout time.Duration) bool {
	d.logger.Info(fmt.Sprintf("Closing client %s", name))

	d.draining.add(name)

	done := make(chan struct{})
	go func() {
		err := c.Close()
		if err != nil {
			// 'errors' can result in things like SIGINT which returns exit code 130,
			// we still log the error but only for debugging purposes.
			d.logger.Debug("Closing client", "client", name, "error", err)
		}
		d.draining.remove(name)
		close(done)
	}()

	// Wait for this specific client to close or timeout.
	select {
	case <-done:
		d.logger.Info(fmt.Sprintf("Closed client %s", name))
		return true
	case <-time.After(timeout):
		d.logger.Warn(
			fmt.Sprintf("Timeout (%s) closing client %s - process may still be running", timeout.String(), name),
		)
		return false
	}
}

// ReloadServers reloads the daemon's MCP servers based on a new configuration.
// It compares the current servers with the new configuration and:
// - Stops servers that have been removed
// - Starts servers that have been added
// - Updates tools for servers where only tools changed
// - Restarts servers with other configuration changes
// - Preserves servers that remain unchanged (keeping their client connections, tools, and health history intact)
func (d *Daemon) ReloadServers(ctx context.Context, newServers []runtime.Server) error {
	d.logger.Info("Starting server reload")

	// Validate all new servers before making any changes.
	var validateErrs error
	for _, srv := range newServers {
		if err := srv.Validate(); err != nil {
			srvErr := fmt.Errorf("invalid server configuration '%s': %w", srv.Name(), err)
			validateErrs = errors.Join(validateErrs, srvErr)
		}
	}
	if validateErrs != nil {
		return fmt.Errorf("server validation failed: %w", validateErrs)
	}

	d.reloadMu.Lock()
	defer d.reloadMu.Unlock()

	existing := serversByNameKey(d.getRuntimeServers())
	incoming := serversByNameKey(newServers)

	// Categorize changes.
	var toRemove []domain.ServerName
	var toAdd []*runtime.Server
	var toUpdateTools []*runtime.Server
	var toRestart []*runtime.Server
	var unchangedCount int

	// Find servers to remove (in current but not in new).
	// The configured name is collected rather than the key, because it is the name that gets reported.
	for key, srv := range existing {
		if _, exists := incoming[key]; !exists {
			toRemove = append(toRemove, srv.Name())
		}
	}

	// Find servers to add or modify (in new).
	for name, srv := range incoming {
		existingSrv, exists := existing[name]
		switch {
		case !exists:
			// New server
			toAdd = append(toAdd, srv)
		case existingSrv.Equals(srv):
			// No changes
			unchangedCount++
		case existingSrv.EqualsExceptTools(srv):
			// Only tools changed
			toUpdateTools = append(toUpdateTools, srv)
		default:
			// Other configuration changed - requires restart
			toRestart = append(toRestart, srv)
		}
	}

	d.logger.Info("Server configuration changes",
		"removed", len(toRemove),
		"added", len(toAdd),
		"tools_updated", len(toUpdateTools),
		"restarted", len(toRestart),
		"unchanged", unchangedCount)

	var errs []error

	// A server keyed in this set is not running, so the reload must not record it as current.
	failed := make(map[string]struct{})

	// Stop removed servers.
	for _, name := range toRemove {
		if err := d.stopMCPServer(name); err != nil {
			d.logger.Error("Failed to stop server", "server", name, "error", err)
			errs = append(errs, fmt.Errorf("stop %s: %w", name, err))
		}
	}

	// Update tools for servers with tools-only changes.
	for _, srv := range toUpdateTools {
		if err := d.clientManager.UpdateTools(srv.Name(), srv.AllowedTools()); err != nil {
			d.logger.Error("Failed to update tools", "server", srv.Name(), "error", err)
			errs = append(errs, fmt.Errorf("update-tools %s: %w", srv.Name(), err))
			failed[srv.Name().Key()] = struct{}{}
		} else {
			d.logger.Info("Updated tools", "server", srv.Name(), "tools", srv.Tools)
		}
	}

	// Restart servers with configuration changes.
	for _, srv := range toRestart {
		d.logger.Info("Restarting server due to configuration changes", "server", srv.Name())

		// Stop the existing server.
		if err := d.stopMCPServer(srv.Name()); err != nil {
			d.logger.Error("Failed to stop server for restart", "server", srv.Name(), "error", err)
			errs = append(errs, fmt.Errorf("restart-stop %s: %w", srv.Name(), err))
			// A stop that timed out, and one whose client is still closing, may leave the process
			// running, so the server stays recorded and the next reload does not start a second
			// instance beside it.
			if !errors.Is(err, errStopTimeout) && !d.draining.has(srv.Name()) {
				failed[srv.Name().Key()] = struct{}{}
			}
			continue
		}

		// Start the server with new configuration.
		if err := d.startMCPServer(ctx, *srv); err != nil {
			d.logger.Error("Failed to start server after restart", "server", srv.Name(), "error", err)
			errs = append(errs, fmt.Errorf("restart-start %s: %w", srv.Name(), err))
			failed[srv.Name().Key()] = struct{}{}
		}
	}

	// Start new servers.
	for _, srv := range toAdd {
		if err := d.startMCPServer(ctx, *srv); err != nil {
			d.logger.Error("Failed to start new server", "server", srv.Name(), "error", err)
			errs = append(errs, fmt.Errorf("add %s: %w", srv.Name(), err))
			failed[srv.Name().Key()] = struct{}{}
		}
	}

	// Update stored runtime servers after reload (even if some operations failed).
	// Failed servers are left out, so the next reload treats them as new and tries to start them again.
	updated := slices.DeleteFunc(slices.Clone(newServers), func(srv runtime.Server) bool {
		_, ok := failed[srv.Name().Key()]
		return ok
	})
	d.setRuntimeServers(updated)

	if len(errs) > 0 {
		d.logger.Error("Server reload completed with errors", "error_count", len(errs))
		return errors.Join(append([]error{fmt.Errorf("server reload had %d errors", len(errs))}, errs...)...)
	}

	d.logger.Info("Server reload completed successfully")
	return nil
}

// stopMCPServer gracefully stops a single MCP server and removes it from tracking.
func (d *Daemon) stopMCPServer(name domain.ServerName) error {
	d.logger.Info("Stopping MCP server", "server", name)

	c, ok := d.clientManager.Client(name)
	if !ok {
		return fmt.Errorf("server '%s' not found", name)
	}

	// Always remove from managers to maintain consistency.
	d.clientManager.Remove(name)
	d.healthTracker.Remove(name)

	// Close the client with timeout.
	if closed := d.closeClientWithTimeout(name, c, d.clientShutdownTimeout); !closed {
		d.logger.Error(
			"MCP server stop timed out - process may still be running and could be leaked",
			"server", name,
			"timeout", d.clientShutdownTimeout,
		)

		return fmt.Errorf(
			"server '%s' failed to stop within timeout %v: %w",
			name,
			d.clientShutdownTimeout,
			errStopTimeout,
		)
	}

	d.logger.Info("MCP server stopped successfully", "server", name)
	return nil
}

// stopPlugins gracefully stops all plugin processes if a plugin manager exists.
func (d *Daemon) stopPlugins() {
	if d.pluginManager == nil {
		return
	}

	d.logger.Info("Stopping plugins")
	if err := d.pluginManager.StopPlugins(); err != nil {
		d.logger.Error("Error stopping plugins", "error", err)
	}
}
