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
// The RawArgs, RawEnv and RawVolumes fields hold the text the file holds, and the Args, Env and Volumes
// methods derive from them with every variable reference resolved, so the two forms cannot disagree.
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
//
// NOTE: Noop accompanies an error as well as a successful no-change call, so a caller must read the
// error before the result.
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
		// The entry is put back, so a save that fails leaves this value holding what the stored file
		// holds and makes the reported Noop true of both.
		if exists {
			c.Servers[key] = current
		} else {
			delete(c.Servers, key)
		}

		return Noop, fmt.Errorf("error saving execution context config: %w", err)
	}

	return op, nil
}

// Args reports the command-line arguments with every variable reference resolved.
// A reference to a variable that is not set resolves to an empty string.
func (s ServerExecutionContext) Args() []string {
	return expandedSlice(s.RawArgs)
}

// Env reports the environment variables with every value's references resolved.
// A reference to a variable that is not set resolves to an empty string.
func (s ServerExecutionContext) Env() map[string]string {
	return expandedMap(s.RawEnv)
}

// Equals reports whether this ServerExecutionContext holds the same stored form as another.
// The resolved form follows from the stored form, so it carries no further difference.
//
// NOTE: The name is the key that holds the entry rather than part of the stored form, so it is not
// compared. A caller that needs to tell two servers apart must compare their identity itself.
func (s ServerExecutionContext) Equals(b ServerExecutionContext) bool {
	if !slices.Equal(s.RawArgs, b.RawArgs) {
		return false
	}

	if !maps.Equal(s.RawEnv, b.RawEnv) {
		return false
	}

	if !maps.Equal(s.RawVolumes, b.RawVolumes) {
		return false
	}

	return true
}

// IsEmpty returns true if the ServerExecutionContext has no args, env vars, or volumes.
func (s ServerExecutionContext) IsEmpty() bool {
	return len(s.RawArgs) == 0 && len(s.RawEnv) == 0 && len(s.RawVolumes) == 0
}

// Volumes reports the volume mappings with every path's references resolved.
// A reference to a variable that is not set resolves to an empty string.
func (s ServerExecutionContext) Volumes() VolumeExecutionContext {
	return expandedMap(s.RawVolumes)
}

// WithArgs returns the context storing the given command-line arguments as given.
func (s ServerExecutionContext) WithArgs(args []string) ServerExecutionContext {
	s.RawArgs = slices.Clone(args)

	return s
}

// WithEnv returns the context storing the given environment variables as given.
func (s ServerExecutionContext) WithEnv(env map[string]string) ServerExecutionContext {
	s.RawEnv = maps.Clone(env)

	return s
}

// WithVolumes returns the context storing the given volume mappings as given.
func (s ServerExecutionContext) WithVolumes(volumes VolumeExecutionContext) ServerExecutionContext {
	s.RawVolumes = maps.Clone(volumes)

	return s
}

// NewExecutionContextConfig returns a newly initialized ExecutionContextConfig.
func NewExecutionContextConfig(path string) *ExecutionContextConfig {
	return &ExecutionContextConfig{
		Servers:  map[string]ServerExecutionContext{},
		filePath: strings.TrimSpace(path),
	}
}

// NewExportedContext returns an execution context storing the given arguments and environment variables
// for a deployment other than the one running now.
//
// NOTE: The values name variables of that deployment, so only the stored form of the returned context
// carries meaning. Its Args and Env methods resolve against this process and must not be read.
func NewExportedContext(name string, args []string, env map[string]string) ServerExecutionContext {
	return ServerExecutionContext{
		Name:    name,
		RawArgs: slices.Clone(args),
		RawEnv:  maps.Clone(env),
	}
}

// ensureLinkedFile creates the file a symlink names where that file is not there yet, so that resolving
// the given path reports a file rather than failing.
//
// NOTE: The operating system follows the link, so a chain of links ending at a file that is not there yet
// has the file the last link names created. A path that is not a symlink is left alone.
func ensureLinkedFile(path string, fileMode os.FileMode) error {
	_, err := os.Stat(path)
	if err == nil {
		// The path reaches a file, so there is nothing to create.
		return nil
	}

	if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("could not inspect the execution context file '%s': %w", path, err)
	}

	// The path reaches nothing, so a link stored at it names a file that is not there yet.
	info, err := os.Lstat(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("could not inspect the execution context path '%s': %w", path, err)
		}

		// Nothing is stored at the path, so the save creates the file itself.
		return nil
	}

	if info.Mode()&os.ModeSymlink == 0 {
		return nil
	}

	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, fileMode)
	if err != nil {
		return fmt.Errorf("could not create the execution context file that '%s' names: %w", path, err)
	}

	if err := f.Close(); err != nil {
		return fmt.Errorf("could not close the execution context file that '%s' names: %w", path, err)
	}

	return nil
}

// ensureStoredTarget reports the file a save replaces and the mode to give it.
//
// NOTE: A path naming a symlink resolves to the file it names, so the link survives the save. Replacing
// the link would leave that file holding what it held before, with every later read taking the new
// location instead. A link naming a file that is not there yet has that file created, so a first save
// through such a link keeps it as well. Permission bits already at least as restrictive as the requested
// ones are kept, so a save does not widen the bits an operator tightened. A rename replaces the file
// itself, so nothing else it carries survives.
func ensureStoredTarget(path string, fileMode os.FileMode) (string, os.FileMode, error) {
	if err := ensureLinkedFile(path, fileMode); err != nil {
		return "", 0, err
	}

	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return "", 0, fmt.Errorf("could not resolve the execution context path '%s': %w", path, err)
		}

		// Nothing is stored at the path yet, so there is no link to follow and no mode to keep.
		return path, fileMode, nil
	}

	info, err := os.Stat(resolved)
	if err != nil {
		return "", 0, fmt.Errorf("could not inspect the execution context file '%s': %w", resolved, err)
	}

	if held := info.Mode().Perm(); held&^fileMode == 0 {
		return resolved, held, nil
	}

	return resolved, fileMode, nil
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

	// The decoder has no key for the name, so each entry takes it from the key that holds it.
	for name, server := range cfg.Servers {
		server.Name = name
		cfg.Servers[name] = server
	}

	return cfg, nil
}

// saveConfig saves the execution context configuration to a file with the specified directory and file permissions.
// The stored file is replaced rather than rewritten, so a save that fails leaves the configuration that
// was stored before it in place.
func (c *ExecutionContextConfig) saveConfig(
	ensureDirFunc func(string) error,
	fileMode os.FileMode,
) error {
	path := c.filePath
	if path == "" {
		return fmt.Errorf("config file path not present")
	}

	// Ensure the directory exists before creating the file.
	if err := ensureDirFunc(filepath.Dir(path)); err != nil {
		return fmt.Errorf("could not ensure execution context directory exists: %w", err)
	}

	target, mode, err := ensureStoredTarget(path, fileMode)
	if err != nil {
		return err
	}

	tmpPath, err := c.writeTempConfig(target, mode)
	if err != nil {
		return err
	}

	if err := os.Rename(tmpPath, target); err != nil {
		return errors.Join(
			fmt.Errorf("could not replace execution context file '%s': %w", target, err),
			os.Remove(tmpPath),
		)
	}

	return nil
}

// writeTempConfig encodes the configuration into a new file beside the given path and reports where that
// file is. The new file is removed unless it holds the whole configuration, so a path is reported only
// when the caller can put it in place of the stored one.
//
// NOTE: The file shares a directory with the stored one, so it sits on the same filesystem and a rename
// onto the stored path is atomic.
func (c *ExecutionContextConfig) writeTempConfig(
	path string,
	fileMode os.FileMode,
) (tmpPath string, err error) {
	dir := filepath.Dir(path)

	f, err := os.CreateTemp(dir, filepath.Base(path)+".tmp-*")
	if err != nil {
		return "", fmt.Errorf("could not create a file to replace '%s': %w", path, err)
	}

	tmpPath = f.Name()

	// NOTE: This runs after the close below, so it removes a file that is closed and incomplete.
	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(tmpPath))
			tmpPath = ""
		}
	}()

	// NOTE: A close that fails to flush loses what was encoded, so that error reaches the caller rather
	// than being reported as a written file.
	defer func() {
		err = errors.Join(err, f.Close())
	}()

	// The file is created private to this user, so the mode the caller asked for is set explicitly.
	if chmodErr := f.Chmod(fileMode); chmodErr != nil {
		return tmpPath, fmt.Errorf("could not set permissions on the file replacing '%s': %w", path, chmodErr)
	}

	if encErr := toml.NewEncoder(f).Encode(c); encErr != nil {
		return tmpPath, fmt.Errorf("could not encode execution context to file '%s': %w", path, encErr)
	}

	// NOTE: The contents reach the device before the caller renames the file into place. A rename can
	// otherwise be durable while the contents are not, which loses the configuration it replaced.
	if syncErr := f.Sync(); syncErr != nil {
		return tmpPath, fmt.Errorf("could not flush the file replacing '%s': %w", path, syncErr)
	}

	return tmpPath, nil
}
