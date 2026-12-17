package config

import (
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/mozilla-ai/mcpd/internal/context"
	"github.com/mozilla-ai/mcpd/internal/domain"
	"github.com/mozilla-ai/mcpd/internal/flags"
	"github.com/mozilla-ai/mcpd/internal/perms"
)

// Init creates the base skeleton configuration file for the mcpd project.
func (d *DefaultLoader) Init(path string) error {
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("%s already exists", path)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("failed to stat %s: %w", path, err)
	}

	content := `servers = []`

	if err := os.WriteFile(path, []byte(content), perms.RegularFile); err != nil {
		return fmt.Errorf("failed to write %s: %w", path, err)
	}

	return nil
}

func (d *DefaultLoader) Load(path string) (Modifier, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, fmt.Errorf("%w: path cannot be empty", ErrConfigLoadFailed)
	}

	_, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%w: config file cannot be found, run: 'mcpd init'", ErrConfigLoadFailed)
		}
		return nil, fmt.Errorf("%w: failed to stat config file (%s): %w", ErrConfigLoadFailed, path, err)
	}

	var cfg *Config
	_, err = toml.DecodeFile(path, &cfg)
	if err != nil {
		return nil, fmt.Errorf(
			"%w: failed to decode config from file (%s): %w",
			ErrConfigLoadFailed,
			flags.DefaultConfigFile,
			err,
		)
	}
	if cfg == nil {
		return nil, fmt.Errorf("%w: config file is empty (%s)", ErrConfigLoadFailed, path)
	}

	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("%w: failed to validate existing config (%s): %w", ErrConfigLoadFailed, path, err)
	}

	// Update the path that loaded this file to track it.
	cfg.configFilePath = path

	return cfg, nil
}

// AddServer attempts to persist a new MCP Server to the configuration file (.mcpd.toml).
// Returns an error without changing the configuration if a server already holds the entry's name key.
func (c *Config) AddServer(entry ServerEntry) error {
	// A server is looked up by its name's key, so a pair sharing one key would collapse onto one server,
	// leaving the other unreachable and its process unmanaged.
	key := domain.ServerName(entry.Name).Key()
	for _, srv := range c.Servers {
		if domain.ServerName(srv.Name).Key() == key {
			return fmt.Errorf(
				"duplicate server name %s: already declared as %s",
				quoted(entry.Name),
				quoted(srv.Name),
			)
		}
	}

	// Add server
	c.Servers = append(c.Servers, entry)

	// Validate servers
	if err := c.validate(); err != nil {
		return err
	}

	// Save
	if err := c.saveConfig(); err != nil {
		return fmt.Errorf("failed to save updated config: %w", err)
	}

	return nil
}

// RemoveServer removes a server entry by name from the configuration file (.mcpd.toml).
func (c *Config) RemoveServer(name string) error {
	idx, err := serverIndex(c.Servers, name)
	if err != nil {
		return err
	}

	c.Servers = slices.Delete(slices.Clone(c.Servers), idx, idx+1)

	if err := c.validate(); err != nil {
		return err
	}

	if err := c.saveConfig(); err != nil {
		return fmt.Errorf("failed to save updated config: %w", err)
	}

	return nil
}

// UpdateServer replaces the entry holding the given server's name, matching the name without regard to
// case, and persists the configuration in one write.
// Returns an error without changing the configuration when no entry holds the name, when two entries hold
// it and neither is named exactly, or when the replacement is not valid.
func (c *Config) UpdateServer(entry ServerEntry) error {
	idx, err := serverIndex(c.Servers, entry.Name)
	if err != nil {
		return err
	}

	previous := c.Servers

	servers := slices.Clone(c.Servers)
	servers[idx] = entry
	c.Servers = servers

	if err := c.validate(); err != nil {
		c.Servers = previous

		return err
	}

	if err := c.saveConfig(); err != nil {
		c.Servers = previous

		return fmt.Errorf("failed to save updated config: %w", err)
	}

	return nil
}

// ListServers returns a deep copy of the currently configured server entries.
// This provides read-only access to the internal configuration: callers may modify or sort the returned entries,
// including their slices and maps, without affecting the live configuration.
func (c *Config) ListServers() []ServerEntry {
	if c.Servers == nil {
		return nil
	}

	servers := make([]ServerEntry, len(c.Servers))
	for i := range c.Servers {
		servers[i] = c.Servers[i].clone()
	}

	return servers
}

// SaveConfig saves the current configuration to the config file.
func (c *Config) SaveConfig() error {
	return c.saveConfig()
}

// Plugin retrieves a plugin by category and name.
func (c *Config) Plugin(category Category, name string) (PluginEntry, bool) {
	if c.Plugins == nil {
		return PluginEntry{}, false
	}

	return c.Plugins.plugin(category, name)
}

// UpsertPlugin creates or updates a plugin entry and saves the configuration.
func (c *Config) UpsertPlugin(category Category, entry PluginEntry) (context.UpsertResult, error) {
	if c.Plugins == nil {
		c.Plugins = &PluginConfig{}
	}

	result, err := c.Plugins.upsertPlugin(category, entry)
	if err != nil {
		return result, err
	}

	if result == context.Noop {
		return result, nil
	}

	if err := c.validate(); err != nil {
		return context.Noop, err
	}

	if err := c.saveConfig(); err != nil {
		return context.Noop, fmt.Errorf("failed to save updated config: %w", err)
	}

	return result, nil
}

// DeletePlugin removes a plugin entry and saves the configuration.
func (c *Config) DeletePlugin(category Category, name string) (context.UpsertResult, error) {
	if c.Plugins == nil {
		return context.Noop, fmt.Errorf("no plugins configured")
	}

	result, err := c.Plugins.deletePlugin(category, name)
	if err != nil {
		return result, err
	}

	if result == context.Noop {
		return result, err
	}

	if err := c.validate(); err != nil {
		return context.Noop, err
	}

	if err := c.saveConfig(); err != nil {
		return context.Noop, fmt.Errorf("failed to save updated config: %w", err)
	}

	return result, nil
}

// MovePlugin moves a plugin within or between categories.
// Use MoveOption functions to specify the operation:
//   - WithToCategory: move to a different category
//   - WithBefore/WithAfter: position relative to another plugin
//   - WithPosition: move to absolute position (1-based)
//   - WithForce: overwrite existing plugin in target category
func (c *Config) MovePlugin(category Category, name string, opts ...MoveOption) (context.UpsertResult, error) {
	if c.Plugins == nil {
		return context.Noop, fmt.Errorf("no plugins configured")
	}

	result, err := c.Plugins.movePlugin(category, name, opts...)
	if err != nil {
		return result, err
	}

	if result == context.Noop {
		return result, nil
	}

	if err := c.validate(); err != nil {
		return context.Noop, err
	}

	if err := c.saveConfig(); err != nil {
		return context.Noop, fmt.Errorf("failed to save updated config: %w", err)
	}

	return result, nil
}

// Server returns the entry holding the given server name, matching the name without regard to case and to
// surrounding whitespace, as it is matched wherever one is supplied.
// Returns an error naming every candidate when two entries hold the name under one key and neither is
// named exactly.
//
// NOTE: A configuration written by an earlier release may hold two names sharing one key, so an exact name
// selects one of the two.
func Server(servers []ServerEntry, name string) (ServerEntry, error) {
	idx, err := serverIndex(servers, name)
	if err != nil {
		return ServerEntry{}, err
	}

	return servers[idx], nil
}

// serverIndex returns the index of the entry holding the given server name.
func serverIndex(servers []ServerEntry, name string) (int, error) {
	// An entry named exactly is selected before the name is trimmed, so an entry whose stored name
	// carries surrounding whitespace can still be named.
	if idx := slices.IndexFunc(servers, func(s ServerEntry) bool { return s.Name == name }); idx >= 0 {
		return idx, nil
	}

	name = strings.TrimSpace(name)
	if name == "" {
		return 0, fmt.Errorf("server name cannot be empty")
	}

	key := domain.ServerName(name).Key()

	matches := make([]int, 0, len(servers))
	for i, s := range servers {
		if domain.ServerName(s.Name).Key() == key {
			matches = append(matches, i)
		}
	}

	switch len(matches) {
	case 0:
		return 0, fmt.Errorf("server %s not found in configuration", quoted(name))
	case 1:
		return matches[0], nil
	}

	for _, i := range matches {
		if servers[i].Name == name {
			return i, nil
		}
	}

	names := make([]string, 0, len(matches))
	for _, i := range matches {
		names = append(names, servers[i].Name)
	}
	slices.Sort(names)

	// NOTE: Each candidate is quoted, or a name keeping surrounding whitespace reads the same as its
	// trimmed sibling and cannot be told apart in the message.
	for i, n := range names {
		names[i] = quoted(n)
	}

	return 0, fmt.Errorf(
		"server %s matches more than one entry: %s, so name one of them exactly",
		quoted(name),
		strings.Join(names, ", "),
	)
}

// quoted renders a configuration value for a message, wrapped in the single quotes the messages in this
// package use, with every character escaped that would end the line it is written on, overwrite that
// line, or read as the quoting itself. It owns the quotes as well as the escaping, so the two cannot
// disagree about which delimiter is in play.
func quoted(value string) string {
	// strconv.Quote escapes a backslash the value holds before anything else, so the escaped quote added
	// below cannot be read as a backslash followed by a quote. Its own double quotes are dropped.
	escaped := strconv.Quote(value)
	escaped = escaped[1 : len(escaped)-1]

	return "'" + strings.ReplaceAll(escaped, "'", `\'`) + "'"
}

// keyFor generates a temporary version of the ServerEntry to be used as a composite key.
// It consists of the name of the server and the package without version information.
func keyFor(entry ServerEntry) serverKey {
	return serverKey{
		Name:    entry.Name,
		Package: stripVersion(entry.Package),
	}
}

// stripVersion removes any version information present at the end of the package.
func stripVersion(pkg string) string {
	// Find the last @ symbol (version separator)
	if idx := strings.LastIndex(pkg, "@"); idx != -1 {
		return pkg[:idx]
	}
	return pkg
}

func stripPrefix(pkg string) string {
	prefixDelim := "::"
	if idx := strings.Index(pkg, prefixDelim); idx != -1 {
		return pkg[idx+len(prefixDelim):]
	}
	return pkg
}

func (c *Config) saveConfig() error {
	if c.configFilePath == "" {
		return fmt.Errorf("config file path not present")
	}

	// Refuse to write a file that could not be loaded back, so a command cannot leave the
	// configuration in a state no later command can repair.
	if err := c.validate(); err != nil {
		return err
	}

	data, err := toml.Marshal(c)
	if err != nil {
		return err
	}

	return os.WriteFile(c.configFilePath, data, perms.RegularFile)
}

// validate orchestrates validation of configuration structure.
func (c *Config) validate() error {
	if err := c.validateServers(); err != nil {
		return err
	}

	if c.Daemon != nil {
		if err := c.Daemon.Validate(); err != nil {
			return fmt.Errorf("daemon configuration error: %w", err)
		}
	}

	if c.Plugins != nil {
		if err := c.Plugins.Validate(); err != nil {
			return fmt.Errorf("plugin configuration error: %w", err)
		}
	}

	return nil
}

// validateServers checks the server config section to ensure there are no errors.
func (c *Config) validateServers() error {
	if err := c.validateFields(); err != nil {
		return err
	}
	if err := c.validateDistinct(); err != nil {
		return err
	}
	return nil
}

// validateFields ensures that all ServerEntry's in Config have a name and package, and that no two of
// them hold the same name.
//
// NOTE: Two names sharing one key are accepted, so a configuration written by an earlier release can be
// read and repaired.
func (c *Config) validateFields() error {
	seen := make(map[string]struct{}, len(c.Servers))

	for _, entry := range c.Servers {
		if strings.TrimSpace(entry.Name) == "" {
			return fmt.Errorf("server entry has empty name")
		}
		if strings.TrimSpace(entry.Package) == "" {
			return fmt.Errorf("server entry has empty package")
		}

		// One name held twice leaves every lookup reaching the first entry only.
		if _, exists := seen[entry.Name]; exists {
			return fmt.Errorf("duplicate server name %s", quoted(entry.Name))
		}

		seen[entry.Name] = struct{}{}
	}

	return nil
}

// validateDistinct ensures that all ServerEntry's in Config are distinct (no duplicate servers allowed).
func (c *Config) validateDistinct() error {
	seen := map[serverKey]struct{}{}

	for _, entry := range c.Servers {
		k := keyFor(entry)
		if _, exists := seen[k]; exists {
			return fmt.Errorf("duplicate server entry: name: %s package: %s", quoted(k.Name), quoted(k.Package))
		}
		seen[k] = struct{}{}
	}
	return nil
}
