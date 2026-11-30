package context

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/mozilla-ai/mcpd/internal/domain"
	"github.com/mozilla-ai/mcpd/internal/files"
	"github.com/mozilla-ai/mcpd/internal/perms"
)

// DefaultLoader loads execution context configurations.
type DefaultLoader struct{}

// ExecutionContextConfig stores execution context data for all configured MCP servers.
type ExecutionContextConfig struct {
	Servers  map[string]ServerExecutionContext `toml:"servers"`
	filePath string                            `toml:"-"`
}

// ServerExecutionContext stores execution context data for an MCP server.
// It owns what the stored form is, so the RawArgs, RawEnv and RawVolumes fields are the ones held on
// disk, and the Args, Env and Volumes methods report them with every variable reference resolved.
// A value is changed through WithArgs, WithEnv or WithVolumes, which set the stored and the resolved
// form together.
//
// NOTE: The resolved form should not be used when starting MCP servers, because it may contain
// cross-server references that pose security risks. Use the server's SafeArgs, SafeEnv and SafeVolumes
// methods (in the runtime package), which filter those out.
type ServerExecutionContext struct {
	// Name is the server name.
	Name string `toml:"-"`

	// RawArgs holds the command-line arguments as the file holds them.
	RawArgs []string `toml:"args,omitempty"`

	// RawEnv holds the environment variables as the file holds them.
	RawEnv map[string]string `toml:"env,omitempty"`

	// RawVolumes holds the volume mappings as the file holds them.
	RawVolumes VolumeExecutionContext `toml:"volumes,omitempty"`

	args    []string               `toml:"-"`
	env     map[string]string      `toml:"-"`
	volumes VolumeExecutionContext `toml:"-"`
}

// VolumeExecutionContext maps volume names to their host paths or named volumes.
// e.g., {"workspace": "/Users/foo/repos/mcpd", "gdrive": "mcp-gdrive"}
type VolumeExecutionContext map[string]string

// Load loads an execution context configuration from the specified path.
func (d *DefaultLoader) Load(path string) (Modifier, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, fmt.Errorf("path cannot be empty")
	}

	cfg, err := loadExecutionContextConfig(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("failed to load execution context config: %w", err)
		}

		// Config doesn't exist yet, so create a new instance to interact with.
		cfg = NewExecutionContextConfig(path)
	}

	return cfg, nil
}

// Get retrieves the execution context for the specified server name.
func (c *ExecutionContextConfig) Get(name string) (ServerExecutionContext, bool) {
	// NOTE: The name is passed on untrimmed, so a stored key keeping whitespace can be named exactly.
	if strings.TrimSpace(name) == "" {
		return ServerExecutionContext{}, false
	}

	if srv, ok := c.Servers[c.key(name)]; ok {
		return ServerExecutionContext{
			Name:       srv.Name,
			args:       slices.Clone(srv.args),
			env:        maps.Clone(srv.env),
			volumes:    maps.Clone(srv.volumes),
			RawArgs:    slices.Clone(srv.RawArgs),
			RawEnv:     maps.Clone(srv.RawEnv),
			RawVolumes: maps.Clone(srv.RawVolumes),
		}, true
	}

	return ServerExecutionContext{}, false
}

// key returns the map key holding the given server name, matching without regard to case and to
// surrounding whitespace. It returns the trimmed name when no entry holds it, so a new entry keeps the
// spelling it was given.
//
// NOTE: A file written by an earlier release may hold two keys sharing one name key. The name selects its
// own key where one holds it exactly, and the first in sorted order otherwise, so a read and the write
// that follows it reach the same entry.
func (c *ExecutionContextConfig) key(name string) string {
	// A key holding the name exactly is selected before the name is trimmed, so a key carrying
	// surrounding whitespace can still be selected.
	if _, exists := c.Servers[name]; exists {
		return name
	}

	trimmed := domain.ServerName(name).String()
	if _, exists := c.Servers[trimmed]; exists {
		return trimmed
	}

	wanted := domain.ServerName(name).Key()

	matches := make([]string, 0, len(c.Servers))
	for k := range c.Servers {
		if domain.ServerName(k).Key() == wanted {
			matches = append(matches, k)
		}
	}

	if len(matches) == 0 {
		return trimmed
	}

	return slices.Min(matches)
}

// List returns all server execution contexts sorted by name.
func (c *ExecutionContextConfig) List() []ServerExecutionContext {
	servers := slices.Collect(maps.Values(c.Servers))

	slices.SortFunc(servers, func(a, b ServerExecutionContext) int {
		return cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})

	return servers
}

// SaveConfig saves the execution context configuration to a file with secure permissions.
// Used for runtime execution contexts that may contain sensitive data.
func (c *ExecutionContextConfig) SaveConfig() error {
	return c.saveConfig(files.EnsureAtLeastSecureDir, perms.SecureFile)
}

// SaveExportedConfig saves the execution context configuration to a file with regular permissions.
// Used for exported configurations that are sanitized and suitable for sharing.
func (c *ExecutionContextConfig) SaveExportedConfig() error {
	return c.saveConfig(files.EnsureAtLeastRegularDir, perms.RegularFile)
}

// Upsert updates the execution context for the given server name.
// If the context is empty and does not exist in config, it does nothing.
// If the context is empty and previously existed in config, it deletes the entry.
// If the context differs from the existing one in config, it updates it.
// If the context is new and non-empty, it adds it.
// Returns the operation performed (Created, Updated, Deleted, or Noop),
// and writes changes to disk if applicable.
func (c *ExecutionContextConfig) Upsert(ec ServerExecutionContext) (UpsertResult, error) {
	if strings.TrimSpace(ec.Name) == "" {
		return Noop, fmt.Errorf("server name cannot be empty")
	}

	if len(c.Servers) == 0 {
		// We've currently got no servers stored in config.
		c.Servers = map[string]ServerExecutionContext{}
	}

	// The configuration holds one spelling of a server name, so an entry is updated under the key that
	// already holds it rather than under the spelling the caller supplied.
	key := c.key(ec.Name)
	ec.Name = key

	current, exists := c.Servers[key]
	var op UpsertResult

	switch {
	case !exists && ec.IsEmpty():
		return Noop, nil // Nothing existing and trying to save an empty server.
	case exists && current.Equals(ec):
		return Noop, nil // No change to existing.
	case ec.IsEmpty():
		delete(c.Servers, key) // Trying to save an empty server over an existing one that wasn't.
		op = Deleted
	case exists:
		op = Updated
		c.Servers[key] = ec
	default:
		op = Created
		c.Servers[key] = ec
	}

	if err := c.SaveConfig(); err != nil {
		return Noop, fmt.Errorf("error saving execution context config: %w", err)
	}

	return op, nil
}

// Args reports the command-line arguments with every variable reference resolved.
func (s ServerExecutionContext) Args() []string {
	return s.args
}

// Env reports the environment variables with every value's references resolved.
func (s ServerExecutionContext) Env() map[string]string {
	return s.env
}

// Equals reports whether this ServerExecutionContext holds the same stored form as another.
// The resolved form follows from the stored form, so it carries no further difference.
func (s *ServerExecutionContext) Equals(b ServerExecutionContext) bool {
	if s.Name != b.Name {
		return false
	}

	if !equalSlices(s.RawArgs, b.RawArgs) {
		return false
	}

	if len(s.RawEnv) != len(b.RawEnv) || !maps.Equal(s.RawEnv, b.RawEnv) {
		return false
	}

	if !maps.Equal(s.RawVolumes, b.RawVolumes) {
		return false
	}

	return true
}

// IsEmpty returns true if the ServerExecutionContext has no args, env vars, or volumes.
func (s *ServerExecutionContext) IsEmpty() bool {
	return len(s.RawArgs) == 0 && len(s.RawEnv) == 0 && len(s.RawVolumes) == 0
}

// Volumes reports the volume mappings with every path's references resolved.
func (s ServerExecutionContext) Volumes() VolumeExecutionContext {
	return s.volumes
}

// WithArgs returns the context holding the given command-line arguments, stored as given and reported
// with every variable reference resolved.
func (s ServerExecutionContext) WithArgs(args []string) ServerExecutionContext {
	s.RawArgs = slices.Clone(args)
	s.args = expandedSlice(args)

	return s
}

// WithEnv returns the context holding the given environment variables, stored as given and reported
// with every value's references resolved.
func (s ServerExecutionContext) WithEnv(env map[string]string) ServerExecutionContext {
	s.RawEnv = maps.Clone(env)
	s.env = expandedMap(env)

	return s
}

// WithVolumes returns the context holding the given volume mappings, stored as given and reported with
// every path's references resolved.
func (s ServerExecutionContext) WithVolumes(volumes VolumeExecutionContext) ServerExecutionContext {
	s.RawVolumes = maps.Clone(volumes)
	s.volumes = expandedMap(volumes)

	return s
}

// NewExecutionContextConfig returns a newly initialized ExecutionContextConfig.
func NewExecutionContextConfig(path string) *ExecutionContextConfig {
	return &ExecutionContextConfig{
		Servers:  map[string]ServerExecutionContext{},
		filePath: strings.TrimSpace(path),
	}
}

// NewExportedContext returns an execution context holding the given arguments and environment variables
// as its stored form, with no variable reference resolved.
//
// NOTE: The values name variables of the deployment the context is written for, so this process must not
// resolve them. The resolved form is empty as a result.
func NewExportedContext(name string, args []string, env map[string]string) ServerExecutionContext {
	return ServerExecutionContext{
		Name:    name,
		RawArgs: slices.Clone(args),
		RawEnv:  maps.Clone(env),
	}
}

// equalSlices compares two string slices for equality, ignoring order.
func equalSlices(a []string, b []string) bool {
	if len(a) != len(b) {
		return false
	}

	sortedA := slices.Clone(a)
	slices.Sort(sortedA)

	sortedB := slices.Clone(b)
	slices.Sort(sortedB)

	return slices.Equal(sortedA, sortedB)
}

// expandedMap returns the values with every variable reference resolved.
// A reference to a variable that is not set resolves to an empty string.
func expandedMap(values map[string]string) map[string]string {
	if values == nil {
		return nil
	}

	out := make(map[string]string, len(values))
	for k, v := range values {
		out[k] = os.ExpandEnv(v)
	}

	return out
}

// expandedSlice returns the values with every variable reference resolved.
// A reference to a variable that is not set resolves to an empty string.
func expandedSlice(values []string) []string {
	if values == nil {
		return nil
	}

	out := make([]string, len(values))
	for i, v := range values {
		out[i] = os.ExpandEnv(v)
	}

	return out
}

// loadExecutionContextConfig loads a runtime execution context file from disk.
//
// Each server in the returned configuration holds its arguments, environment variables and volume
// mappings as the file holds them, and reports them with every ${VAR} reference resolved. A reference to
// a variable that is not set resolves to an empty string.
func loadExecutionContextConfig(path string) (*ExecutionContextConfig, error) {
	cfg := NewExecutionContextConfig(path)

	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("execution context file '%s' does not exist: %w", path, err)
		}

		return nil, fmt.Errorf("could not stat execution context file '%s': %w", path, err)
	}

	if _, err := toml.DecodeFile(path, cfg); err != nil {
		return nil, fmt.Errorf("execution context file '%s' could not be parsed: %w", path, err)
	}

	// The decoder fills the stored fields, so the derived ones are computed from them here.
	for name, server := range cfg.Servers {
		server.Name = name
		server.args = expandedSlice(server.RawArgs)
		server.env = expandedMap(server.RawEnv)
		server.volumes = expandedMap(server.RawVolumes)

		cfg.Servers[name] = server
	}

	return cfg, nil
}

// saveConfig saves the execution context configuration to a file with the specified directory and file permissions.
func (c *ExecutionContextConfig) saveConfig(ensureDirFunc func(string) error, fileMode os.FileMode) error {
	path := c.filePath
	if path == "" {
		return fmt.Errorf("config file path not present")
	}

	// Ensure the directory exists before creating the file.
	if err := ensureDirFunc(filepath.Dir(path)); err != nil {
		return fmt.Errorf("could not ensure execution context directory exists: %w", err)
	}

	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_TRUNC, fileMode)
	if err != nil {
		return fmt.Errorf("could not create file '%s': %w", path, err)
	}

	// Defer the closing of the file once it's opened.
	// Ensuring that if an error occurs during closing, then it can be passed back to the caller.
	defer func(f *os.File) {
		closeErr := f.Close()
		if closeErr != nil {
			err = errors.Join(err, closeErr)
		}
	}(f)

	encoder := toml.NewEncoder(f)
	if err := encoder.Encode(c); err != nil {
		return fmt.Errorf("could not encode execution context to file '%s': %w", path, err)
	}

	return nil
}
