package runtime

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/mozilla-ai/mcpd/internal/config"
	"github.com/mozilla-ai/mcpd/internal/context"
	"github.com/mozilla-ai/mcpd/internal/domain"
)

// Server composes static config with runtime overrides.
type Server struct {
	config.ServerEntry
	context.ServerExecutionContext

	// volumes is the combined view of static volume config and runtime volume mappings.
	// Use SafeVolumes() to access with cross-server reference filtering applied.
	volumes []Volume
}

type Servers []Server

// Volume combines volume configuration from both static config and runtime context.
type Volume struct {
	config.VolumeEntry

	// Name is the user-facing volume name.
	// e.g., "workspace", "kubeconfig", "gdrive".
	Name string

	// From is the host path or named volume supplied by the user.
	// e.g., "/Users/foo/repos/mcpd" or "mcp-gdrive".
	From string
}

// String formats the volume as a Docker volume mount string.
// Returns format: "from:path" (e.g., "/Users/foo/repos:/workspace" or "mcp-gdrive:/data").
func (v Volume) String() string {
	return fmt.Sprintf("%s:%s", v.From, v.Path)
}

// AllowedTools returns the tool names the operator allowed for this server.
func (s *Server) AllowedTools() []domain.ToolName {
	tools := make([]domain.ToolName, 0, len(s.Tools))
	for _, tool := range s.Tools {
		tools = append(tools, domain.ToolName(tool))
	}

	return tools
}

// Name returns the server's name as the operator configured it.
func (s *Server) Name() domain.ServerName {
	return domain.ServerName(s.ServerEntry.Name)
}

// Equals compares two Server instances for complete equality.
// Returns true if both ServerEntry and ServerExecutionContext are equal.
func (s *Server) Equals(other *Server) bool {
	if other == nil {
		return false
	}

	// Compare static configuration.
	if !s.ServerEntry.Equals(&other.ServerEntry) {
		return false
	}

	// Compare runtime execution context.
	if !s.ServerExecutionContext.Equals(other.ServerExecutionContext) {
		return false
	}

	return true
}

// EqualsExceptTools compares this server with another and returns true if only the Tools field differs.
// All other configuration fields (including execution context) must be identical for this to return true.
func (s *Server) EqualsExceptTools(other *Server) bool {
	if other == nil {
		return false
	}

	// First check if execution context is identical.
	if !s.ServerExecutionContext.Equals(other.ServerExecutionContext) {
		return false
	}

	// Then check if only tools differ in ServerEntry.
	return s.EqualExceptTools(&other.ServerEntry)
}

// SafeArgs returns the server's command-line arguments with cross-server references filtered out.
func (s *Server) SafeArgs() []string {
	return s.filterArgs()
}

// SafeEnv returns the server's entire set of environment variables with cross-server references
// filtered out and server-specific overrides applied.
func (s *Server) SafeEnv() []string {
	return s.safeEnvWithBase(os.Environ())
}

// SafeEnvIsolated returns only the server's configured environment variables without inheriting from os.Environ().
// Cross-server references are filtered out.
func (s *Server) SafeEnvIsolated() []string {
	return s.safeEnvWithBase(nil)
}

// SafeVolumes returns the server's volumes with cross-server references filtered out.
func (s *Server) SafeVolumes() []Volume {
	return s.filterVolumes(s.volumes)
}

// computeVolumes populates the volumes field by combining static config with runtime mappings.
// Only includes volumes that either have runtime config or are required.
func (s *Server) computeVolumes() {
	runtimeVolumes := s.ServerExecutionContext.Volumes()

	s.volumes = make([]Volume, 0, len(s.ServerEntry.Volumes))
	for name, entry := range s.ServerEntry.Volumes {
		from, exists := runtimeVolumes[name]

		// Skip optional volumes without runtime configuration.
		if !entry.Required && !exists {
			continue
		}

		s.volumes = append(s.volumes, Volume{
			Name:        name,
			VolumeEntry: entry,
			From:        from,
		})
	}
}

// safeEnvWithBase safely builds the server's environment starting from the given base environment.
func (s *Server) safeEnvWithBase(baseEnvs []string) []string {
	env := s.Env()

	overrideEnvs := make([]string, 0, len(env))
	for k, v := range env {
		overrideEnvs = append(overrideEnvs, fmt.Sprintf("%s=%s", k, v))
	}

	// Merge the server's environment variables on top of the base environment.
	mergedEnvs := mergeEnvs(baseEnvs, overrideEnvs)

	// Filter the environment to remove vars for other MCP servers or mcpd itself.
	filteredEnvs := s.filterEnv(mergedEnvs)

	return filteredEnvs
}

// validateRequiredEnvVars checks that all required environment variables are set and non-empty.
func (s *Server) validateRequiredEnvVars() error {
	var errs error

	env := s.Env()

	for _, key := range s.RequiredEnvVars {
		// TODO: Verify if we need to check the value (and what is valid for a value).
		if v, ok := env[key]; !ok || v == "" {
			errs = errors.Join(errs, fmt.Errorf("required env var %s not set or empty", key))
		}
	}

	return errs
}

// validateRequiredPositionalArgs verifies that required positional arguments are present.
// Positional args must appear before any flag arguments (--arg).
func (s *Server) validateRequiredPositionalArgs() error {
	var errs error
	positionalCount := 0

	// Count positional args (non-flag arguments before the first flag)
	for _, arg := range s.Args() {
		if strings.HasPrefix(arg, "--") {
			break // Stop counting at first flag
		}
		positionalCount++
	}

	// Check if we have enough positional arguments
	requiredCount := len(s.RequiredPositionalArgs)
	if positionalCount < requiredCount {
		errs = errors.Join(errs, fmt.Errorf("expected %d positional arguments, got %d", requiredCount, positionalCount))
		// Optionally report which ones are missing for better UX
		for i := positionalCount; i < requiredCount; i++ {
			errs = errors.Join(
				errs,
				fmt.Errorf("missing required positional argument: %s", s.RequiredPositionalArgs[i]),
			)
		}
	}

	return errs
}

// validateRequiredValueArgs verifies all required arguments that must have values are present with values.
func (s *Server) validateRequiredValueArgs() error {
	var errs error

	args := s.Args()

	// Validate required value args (must have an associated value)
	for _, key := range s.RequiredValueArgs {
		found := false
		// Using counter to allow us to look ahead to check for values that are supplied separately.
		// e.g. ["--foo=bar"] vs. ["--foo", "bar"] which are both valid.
		for i := 0; i < len(args); i++ {
			arg := args[i]

			// Validate --foo=bar
			if strings.HasPrefix(arg, key+"=") {
				found = true
				break
			}

			// Validate --foo bar
			// NOTE: Doesn't support validating short flags being the next value.
			if arg == key && i+1 < len(args) && !strings.HasPrefix(args[i+1], "--") {
				found = true
				break
			}
		}
		if !found {
			errs = errors.Join(errs, fmt.Errorf("required argument %s with value missing", key))
		}
	}

	return errs
}

// validateRequiredBoolArgs ensures all required boolean flags are present in the arguments.
func (s *Server) validateRequiredBoolArgs() error {
	var errs error

	args := s.Args()

	// Validate required bool args (must be present, no value needed)
	for _, key := range s.RequiredBoolArgs {
		found := false

		for _, arg := range args {
			if arg == key {
				found = true
				break
			}
		}
		if !found {
			errs = errors.Join(errs, fmt.Errorf("required boolean flag %s missing", key))
		}
	}

	return errs
}

// validateRequiredVolumes checks that all required volumes have runtime configuration.
func (s *Server) validateRequiredVolumes() error {
	var errs error

	runtimeVolumes := s.ServerExecutionContext.Volumes()

	for name, entry := range s.ServerEntry.Volumes {
		if entry.Required {
			from, exists := runtimeVolumes[name]
			if !exists || from == "" {
				errs = errors.Join(errs, fmt.Errorf("required volume '%s' not configured or empty", name))
			}
		}
	}

	return errs
}

// Validate can be used to ensure that any required env vars and args declared in config, are present in the runtime config.
func (s *Server) Validate() error {
	var errs error

	if envErrs := s.validateRequiredEnvVars(); envErrs != nil {
		errs = errors.Join(errs, envErrs)
	}

	if positionalArgsErrs := s.validateRequiredPositionalArgs(); positionalArgsErrs != nil {
		errs = errors.Join(errs, positionalArgsErrs)
	}

	if valueArgsErrs := s.validateRequiredValueArgs(); valueArgsErrs != nil {
		errs = errors.Join(errs, valueArgsErrs)
	}

	if boolArgsErrs := s.validateRequiredBoolArgs(); boolArgsErrs != nil {
		errs = errors.Join(errs, boolArgsErrs)
	}

	if volumeErrs := s.validateRequiredVolumes(); volumeErrs != nil {
		errs = errors.Join(errs, volumeErrs)
	}

	return errs
}

func (s *Server) exportArgs(appName string, recordContractFunc func(k, v string)) []string {
	args := make([]string, 0, len(s.RequiredPositionalArgs)+len(s.RequiredValueArgs)+len(s.RequiredBoolArgs))

	// Add required positional args first (they must come before any flags).
	// Transform each positional arg to use an environment variable placeholder.
	for _, argName := range s.RequiredPositionalArgs {
		// Create env var name based on argument name for clarity
		envVarName := buildEnvVarName(appName, s.Name().String(), argName)
		envVarRef := fmt.Sprintf("${%s}", envVarName)
		args = append(args, envVarRef)
		recordContractFunc(envVarName, envVarRef)
	}

	// Add all required bool args (flags).
	args = append(args, s.RequiredBoolArgs...)

	// Transform and add the required args that need values.
	for _, v := range s.RequiredValueArgs {
		t := transformValueArg(appName, s.Name().String(), v)
		args = append(args, t.FormattedArg)                 // Track for portable execution context export.
		recordContractFunc(t.EnvVarName, t.EnvVarReference) // Track for contract export (e.g. '.env' file).
	}

	// Capture the required args we've now seen (only flag args, not positional).
	seen := make(map[string]struct{}, len(s.RequiredValueArgs)+len(s.RequiredBoolArgs))
	// Start after positional args to only track flag arguments
	for i := len(s.RequiredPositionalArgs); i < len(args); i++ {
		k := extractArgNameWithPrefix(args[i])
		seen[k] = struct{}{}
	}

	// Include any additional args that were set in the runtime config.
	args = append(args, s.exportRuntimeArgs(appName, seen, recordContractFunc)...)

	return args
}

// envVarsToContract converts environment variable mappings to contract format.
// Takes a map of env var name → placeholder reference (e.g., "API_KEY" → "${MCPD__SERVER__API_KEY}")
// Returns a map of placeholder name → placeholder reference (e.g., "MCPD__SERVER__API_KEY" → "${MCPD__SERVER__API_KEY}")
// envServerName returns name in the form it takes inside an environment variable name.
//
// NOTE: A hyphen and an underscore both become an underscore, so this form does not distinguish two
// names that differ only by which of the two they use.
func envServerName(name domain.ServerName) string {
	return strings.ReplaceAll(strings.ToUpper(name.String()), "-", "_")
}

func envVarsToContract(envs map[string]string) map[string]string {
	contract := make(map[string]string, len(envs))

	for _, placeholderRef := range envs {
		// Extract placeholder name from reference: "${MCPD__SERVER__VAR}" → "MCPD__SERVER__VAR"
		if strings.HasPrefix(placeholderRef, "${") && strings.HasSuffix(placeholderRef, "}") {
			placeholderName := strings.TrimSpace(placeholderRef[2 : len(placeholderRef)-1])
			// Skip empty placeholder names
			if placeholderName != "" {
				contract[placeholderName] = placeholderRef
			}
		}
	}

	return contract
}

// exportEnvVars generates environment variable placeholders for both required and runtime env vars.
// Returns a map where keys are env var names (e.g., "API_KEY") and values are placeholder references (e.g., "${MCPD__SERVER__API_KEY}").
func (s *Server) exportEnvVars(appName string) map[string]string {
	envs := map[string]string{}

	// Any required env names from config should be included.
	for _, k := range s.RequiredEnvVars {
		envVarName := buildEnvVarName(appName, s.Name().String(), k)
		envs[k] = fmt.Sprintf("${%s}", envVarName)
	}

	// Update with any vars that were set in runtime execution context config.
	for k := range s.Env() {
		// Skip if we've already captured this variable via required env vars.
		if _, ok := envs[k]; !ok {
			envVarName := buildEnvVarName(appName, s.Name().String(), k)
			envs[k] = fmt.Sprintf("${%s}", envVarName)
		}
	}

	return envs
}

// partitionArgs separates arguments into positional (non-flag) and flag arguments.
// Positional args come before any flags. Once a flag is encountered, all remaining
// args are treated as flags or flag values.
func partitionArgs(args []string) (positional []string, flags []string) {
	for i, arg := range args {
		if strings.HasPrefix(arg, "--") {
			// split here
			positional = args[:i]
			flags = args[i:]
			return
		}
	}
	// no flags found
	positional = args
	return
}

// exportPositionalArgs transforms positional arguments into environment variable placeholders.
// Arguments are numbered starting from 1 (ARG_1, ARG_2, etc.).
func (s *Server) exportPositionalArgs(
	positional []string,
	appName string,
	recordContractFunc func(k, v string),
) []string {
	if len(positional) == 0 {
		return nil
	}

	result := make([]string, 0, len(positional))
	for i := range positional {
		// Number positional args starting from 1.
		argKey := fmt.Sprintf("ARG_%d", i+1)
		envVarName := buildEnvVarName(appName, s.Name().String(), argKey)
		envVarRef := fmt.Sprintf("${%s}", envVarName)
		result = append(result, envVarRef)
		recordContractFunc(envVarName, envVarRef)
	}
	return result
}

// exportFlagArgs processes flag arguments and transforms them into environment variable placeholders.
func (s *Server) exportFlagArgs(
	flags []string,
	appName string,
	seen map[string]struct{},
	recordContractFunc func(k, v string),
) []string {
	if len(flags) == 0 {
		return nil
	}

	var result []string
	for i := 0; i < len(flags); i++ {
		flag := flags[i]

		// Skip non-flag arguments (values).
		if !strings.HasPrefix(flag, "--") {
			continue
		}

		argName := extractArgNameWithPrefix(flag)

		// Skip if already processed.
		if _, ok := seen[argName]; ok {
			continue
		}

		// Handle --arg=value format.
		if strings.Contains(flag, "=") {
			t := transformValueArg(appName, s.Name().String(), flag)
			result = append(result, t.FormattedArg)
			recordContractFunc(t.EnvVarName, t.EnvVarReference)
			seen[argName] = struct{}{}
			continue
		}

		// Handle --arg value format (check next item).
		if i+1 < len(flags) && !strings.HasPrefix(flags[i+1], "--") {
			t := transformValueArg(appName, s.Name().String(), flag)
			result = append(result, t.FormattedArg)
			recordContractFunc(t.EnvVarName, t.EnvVarReference)
			seen[argName] = struct{}{}
			i++ // Skip the value.
			continue
		}

		// Handle boolean flag.
		result = append(result, flag)
		seen[argName] = struct{}{}
	}

	return result
}

func (s *Server) exportRuntimeArgs(
	appName string,
	seen map[string]struct{},
	recordContractFunc func(k, v string),
) []string {
	// Filter out args with cross-server references.
	filteredArgs := s.filterArgs()
	if len(filteredArgs) == 0 {
		return nil
	}

	// Partition into positional and flag arguments.
	positional, flags := partitionArgs(filteredArgs)

	// Process each type separately and combine results.
	var result []string
	result = append(result, s.exportPositionalArgs(positional, appName, recordContractFunc)...)
	result = append(result, s.exportFlagArgs(flags, appName, seen, recordContractFunc)...)

	return result
}

func (s *Servers) Export(path string) (map[string]string, error) {
	servers := *s
	if len(servers) == 0 {
		return nil, fmt.Errorf("export error, no servers defined in runtime config")
	}

	const appName = "mcpd" // TODO: Reference shared app name from somewhere without cyclic import issues.

	contract := make(map[string]string)
	pec := context.NewExecutionContextConfig(path)

	for _, srv := range servers {
		// Export env vars.
		envs := srv.exportEnvVars(appName)
		maps.Copy(contract, envVarsToContract(envs))

		// Export args.
		args := srv.exportArgs(appName, func(k, v string) {
			contract[k] = v
		})

		// TODO: Export volumes similar to args and env, creating contract entries for volume paths.

		// Store the parsed and sanitized data in the new portable execution context.
		pec.Servers[srv.Name().String()] = context.NewExportedContext(srv.Name().String(), args, envs)
	}

	// Save the fully formed portable execution context.
	err := pec.SaveExportedConfig()
	if err != nil {
		return nil, fmt.Errorf("export error, failed to save portable execution config: %v", err)
	}

	return contract, nil
}

// AggregateConfigs merges static server config with any matching execution context overrides.
// Returns (unresolved) runtime configuration for all servers.
func AggregateConfigs(
	cfg config.Modifier,
	executionContextCfg context.Modifier,
) (Servers, error) {
	var runtimeCfg []Server

	// A server is indexed by its name's key, so a pair sharing one key would collapse onto one server,
	// leaving the other unreachable and its process unmanaged.
	seen := make(map[string]string, len(cfg.ListServers()))

	// A server resolves its own values under a prefix built from its name, so a pair sharing one
	// prefix would each resolve the other's values.
	seenEnvNames := make(map[string]string, len(cfg.ListServers()))

	for _, s := range cfg.ListServers() {
		name := domain.ServerName(s.Name)

		key := name.Key()
		if first, ok := seen[key]; ok {
			return nil, fmt.Errorf("duplicate server name '%s': already declared as '%s'", s.Name, first)
		}

		seen[key] = s.Name

		envName := envServerName(name)
		if first, ok := seenEnvNames[envName]; ok {
			return nil, fmt.Errorf(
				"server names '%s' and '%s' share one environment variable prefix",
				s.Name,
				first,
			)
		}

		seenEnvNames[envName] = s.Name

		runtimeServer := Server{
			ServerEntry: config.ServerEntry{
				Name:                   s.Name,
				Package:                s.Package,
				Tools:                  s.Tools,
				RequiredEnvVars:        s.RequiredEnvVars,
				RequiredPositionalArgs: s.RequiredPositionalArgs,
				RequiredValueArgs:      s.RequiredValueArgs,
				RequiredBoolArgs:       s.RequiredBoolArgs,
				Volumes:                s.Volumes,
			},
		}

		// Update with execution context if we have any for this server.
		// Get returns a copy, so the whole context is taken rather than field by field.
		if executionCtx, ok := executionContextCfg.Get(s.Name); ok {
			runtimeServer.ServerExecutionContext = executionCtx
		}

		// Populate volumes field by combining static config with runtime mappings.
		runtimeServer.computeVolumes()

		runtimeCfg = append(runtimeCfg, runtimeServer)
	}

	return runtimeCfg, nil
}

// mergeEnvs combines two environment slices, applying overrides where keys overlap.
// Later values take precedence, with overrideEnvs replacing entries from baseEnvs.
func mergeEnvs(baseEnvs, overrideEnvs []string) []string {
	envMap := make(map[string]string, len(baseEnvs))

	for _, e := range baseEnvs {
		parts := strings.SplitN(e, "=", 2)
		if len(parts) == 2 {
			envMap[parts[0]] = parts[1]
		}
	}

	for _, e := range overrideEnvs {
		parts := strings.SplitN(e, "=", 2)
		if len(parts) == 2 {
			envMap[parts[0]] = parts[1]
		}
	}

	result := make([]string, 0, len(envMap))
	for k, v := range envMap {
		result = append(result, fmt.Sprintf("%s=%s", k, v))
	}
	return result
}

// containsIllegalReference reports whether the value contains references to MCP servers other than
// the specified server or to application-level (mcpd) variables.
//
// The serverName parameter **must** be already normalized (uppercase with hyphens replaced by underscores).
// For example, "mcp-discord" should be passed as "MCP_DISCORD".
//
// Returns true if the value contains variable references in any of these patterns:
//   - ${MCPD__OTHER_SERVER__VAR} - reference to different server
//   - $(MCPD__OTHER_SERVER__VAR) - reference to different server
//   - $MCPD__OTHER_SERVER__VAR   - reference to different server
//   - ${MCPD_APP_VAR}            - reference to application variable (always illegal)
//   - $(MCPD_APP_VAR)            - reference to application variable (always illegal)
//   - $MCPD_APP_VAR              - reference to application variable (always illegal)
//
// Matching is case-insensitive and somewhat permissive to err on the side of security.
func containsIllegalReference(serverName string, value string) bool {
	const spacer = "__"

	appName := "MCPD" // TODO: Fix import cycle that occurs if we use strings.ToUpper(cmd.AppName())
	// appPrefix := appName + spacer

	// Define a regex that can identify use of other server's vars AND app-level vars inside expansions:
	// ${MCPD__SERVER_2__ANYTHING}  - other server vars
	// $(MCPD__SERVER_2__ANYTHING)  - other server vars
	// $MCPD__SERVER_2__ANYTHING    - other server vars
	// ${MCPD_APP_VAR}              - app-level vars
	// $(MCPD_APP_VAR)              - app-level vars
	// $MCPD_APP_VAR                - app-level vars
	valRefRe := regexp.MustCompile(
		`(?i)\$(?:\{|\()?` +
			regexp.QuoteMeta(appName) + "_{1,2}" + // "MCPD_" or "MCPD__"
			`(?:` +
			`([A-Z0-9_]+)` + spacer + `[^{}\s)\$]+|` + // Server pattern: MCPD__SERVER__VAR
			`([A-Z0-9_]+)` + // App pattern: MCPD_VAR
			`)` +
			`(?:\}|\))?`,
	)

	matches := valRefRe.FindAllStringSubmatch(value, -1)
	if matches == nil {
		return false
	}

	for _, match := range matches {
		if len(match) > 1 {
			sn := strings.TrimSpace(match[1])
			if sn != "" && sn != serverName { // Server var for different server
				return true
			}

			if match[2] != "" { // App-level var (always illegal)
				return true
			}
		}
	}

	return false
}

// filterEnv removes environment variables that appear to be intended for other MCP servers
// or for the mcpd application itself.
//
// Environment variable formats:
//   - Application vars: MCPD_{VAR_NAME}
//   - Server vars: MCPD__{SERVER_NAME}__[{ARG}__]{VAR_NAME} (created via 'mcpd config export')
//
// Filtering rules:
//  1. Variables with keys for other servers or app vars are removed
//  2. Variables with values referencing other servers or app vars are removed
//  3. Malformed variables (missing '=') are ignored
//  4. Matching is case-insensitive and permissive for security
//
// Examples of filtered content:
//   - Key: MCPD__OTHER_SERVER__CONFIG=value
//   - Value: CONFIG=${MCPD__OTHER_SERVER__HOST}
//   - Value: CONFIG=${MCPD_APP_SECRET}
//   - Value: partial${MCPD__OTHER_SERVER__TOKEN}reference
//   - Malformed: VAR_WITHOUT_EQUALS
//
// The method uses RawEnv (unexpanded environment variables) to detect cross-server references
// that would be missed after environment variable expansion.
//
// Returns a sorted slice of allowed environment variables in "KEY=VALUE" format.
// Returns an empty slice if env is nil.
func (s *Server) filterEnv(env []string) []string {
	if len(env) == 0 {
		return []string{}
	}

	appName := "MCPD" // TODO: Fix import cycle that occurs if we use strings.ToUpper(cmd.AppName())
	srvName := envServerName(s.Name())

	// MCP server specific naming
	appPrefix := fmt.Sprintf("%s__", appName)                 // "MCPD__"
	serverPrefix := fmt.Sprintf("%s%s__", appPrefix, srvName) // "MCPD__TIME__"

	// mcpd specific naming (for checking after matching on MCP servers).
	reservedAppPrefix := appName + "_" // MCPD_

	var filtered []string

	for _, kv := range env {
		idx := strings.IndexByte(kv, '=')
		if idx < 0 {
			continue // Probably a malformed entry, ignore.
		}

		key := kv[:idx]
		value := kv[idx+1:]

		// A prefix names a server or mcpd itself, so it is read without regard to case.
		upperKey := strings.ToUpper(key)

		// Specifically for another server (drop).
		if strings.HasPrefix(upperKey, appPrefix) && !strings.HasPrefix(upperKey, serverPrefix) {
			continue // Ignored
		}

		// We don't allow any MCP server to be given access to mcpd application level variables.
		if strings.HasPrefix(upperKey, reservedAppPrefix) && !strings.HasPrefix(upperKey, appPrefix) {
			continue // Ignored
		}

		if s.referencesAnotherServer(srvName, key, value) {
			continue // Ignored - contains cross-server reference
		}

		filtered = append(filtered, kv)
	}

	slices.Sort(filtered)
	return filtered
}

// filterArgs filters the server's command-line arguments to remove any that contain cross-server
// references. A reference is only visible before it is resolved, so the stored form decides.
func (s *Server) filterArgs() []string {
	if len(s.RawArgs) == 0 {
		return []string{}
	}

	srvName := envServerName(s.Name())
	args := s.Args()

	filtered := make([]string, 0, len(s.RawArgs))

	// args[i] pairs with s.RawArgs[i]: Args reports one resolved value per stored value, in order.
	for i, rawArg := range s.RawArgs {
		if containsIllegalReference(srvName, rawArg) {
			continue // Ignored - raw value contains cross-server reference
		}

		filtered = append(filtered, args[i])
	}

	return filtered
}

// filterVolumes filters out volumes that contain cross-server references in their From paths.
func (s *Server) filterVolumes(volumes []Volume) []Volume {
	if len(volumes) == 0 {
		return []Volume{}
	}

	srvName := envServerName(s.Name())
	filtered := make([]Volume, 0, len(volumes))

	for _, vol := range volumes {
		// Check for cross-server references using raw (unexpanded) values when available.
		checkValue := vol.From
		if rawPath, exists := s.RawVolumes[vol.Name]; exists {
			checkValue = rawPath // Use raw value if this volume came from server config
		}

		if containsIllegalReference(srvName, checkValue) {
			continue // Ignored - contains cross-server reference
		}

		filtered = append(filtered, vol)
	}

	return filtered
}

// referencesAnotherServer reports whether the variable named key refers to an environment variable
// belonging to a server other than srvName, or to mcpd itself.
//
// A reference survives only in the stored value, because resolving one replaces it with the value it
// names. A stored value therefore decides when the server configured one for key, and the resolved
// value decides for a variable the server inherited.
//
// NOTE: A stored key must be matched exactly, because only an exact match shows that the stored value
// produced this variable. An environment holds two names differing only by case as two variables, so a
// key that matches a stored key without regard to case can still name an inherited variable.
func (s *Server) referencesAnotherServer(srvName string, key string, resolved string) bool {
	if stored, ok := s.RawEnv[key]; ok {
		return containsIllegalReference(srvName, stored)
	}

	return containsIllegalReference(srvName, resolved)
}
