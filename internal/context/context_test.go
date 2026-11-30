package context

import (
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// expandedForm is the resolved form a test expects a loaded entry to report.
type expandedForm struct {
	Name string
	args []string
	env  map[string]string
}

// TestAccessors_ReportACopy pins that a caller cannot change what a context stores by writing to a
// value it reported.
func TestAccessors_ReportACopy(t *testing.T) {
	t.Parallel()

	srv := ServerExecutionContext{Name: "github"}.
		WithArgs([]string{"--kept"}).
		WithEnv(map[string]string{"TOKEN": "kept"}).
		WithVolumes(VolumeExecutionContext{"workspace": "/kept"})

	srv.Args()[0] = "--changed"
	srv.Env()["TOKEN"] = "changed"
	srv.Volumes()["workspace"] = "/changed"

	require.Equal(t, []string{"--kept"}, srv.Args())
	require.Equal(t, map[string]string{"TOKEN": "kept"}, srv.Env())
	require.Equal(t, VolumeExecutionContext{"workspace": "/kept"}, srv.Volumes())
}

func TestLoadOrInitExecutionContext(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		setup      func(t *testing.T) string
		wantErr    bool
		expectInit bool
	}{
		{
			name: "file does not exist - returns initialized config",
			setup: func(t *testing.T) string {
				return filepath.Join(t.TempDir(), "nonexistent.toml")
			},
			wantErr:    false,
			expectInit: true,
		},
		{
			name: "file exists and is valid",
			setup: func(t *testing.T) string {
				dir := t.TempDir()
				path := filepath.Join(dir, "valid.toml")
				content := `
[servers.myserver]
args = ["--foo", "--bar"]
[servers.myserver.env]
FOO = "bar"
`
				err := os.WriteFile(path, []byte(content), 0o644)
				require.NoError(t, err)
				return path
			},
			wantErr:    false,
			expectInit: false,
		},
		{
			name: "file exists but is malformed",
			setup: func(t *testing.T) string {
				dir := t.TempDir()
				path := filepath.Join(dir, "bad.toml")
				content := "not [valid"
				err := os.WriteFile(path, []byte(content), 0o644)
				require.NoError(t, err)
				return path
			},
			wantErr:    true,
			expectInit: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			path := tc.setup(t)
			loader := DefaultLoader{}
			cfg, err := loader.Load(path)

			if tc.wantErr {
				require.Error(t, err)
				require.ErrorContains(t, err, "failed to load execution context config")
				require.ErrorContains(t, err, "could not be parsed")
				return
			}

			require.NoError(t, err)

			if tc.expectInit {
				_, ok := cfg.Get("myserver")
				require.False(t, ok)
			} else {
				server, ok := cfg.Get("myserver")
				require.True(t, ok)
				require.Equal(t, []string{"--foo", "--bar"}, server.Args())
				require.Equal(t, "bar", server.Env()["FOO"])
			}
		})
	}
}

func TestSaveAndLoadExecutionContextConfig(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	// Include extra, currently non-existing folder along the way.
	path := filepath.Join(dir, ".config", "mcpd", "secrets.dev.toml")

	original := NewExecutionContextConfig(path)
	original.Servers = map[string]ServerExecutionContext{
		"alpha": ServerExecutionContext{Name: "alpha"}.
			WithArgs([]string{"--debug"}).
			WithEnv(map[string]string{"KEY": "VALUE"}),
	}

	require.NoError(t, original.SaveConfig())

	loader := DefaultLoader{}
	loaded, err := loader.Load(path)
	require.NoError(t, err)

	require.Equal(t, original, loaded)
}

func TestUpsert(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		existing       map[string]ServerExecutionContext
		input          ServerExecutionContext
		expectedResult UpsertResult
		verify         func(t *testing.T, cfg *ExecutionContextConfig, path string)
	}{
		{
			name:     "new empty",
			existing: nil,
			input: ServerExecutionContext{
				Name:    "foo",
				RawArgs: []string{},
				RawEnv:  map[string]string{},
			},
			expectedResult: Noop,
			verify: func(t *testing.T, cfg *ExecutionContextConfig, path string) {
				_, exists := cfg.Servers["foo"]
				require.False(t, exists)
				_, err := os.Stat(path)
				require.Error(t, err)
			},
		},
		{
			name:     "new non empty",
			existing: nil,
			input: ServerExecutionContext{
				Name:    "bar",
				RawArgs: []string{"--foo"},
				RawEnv:  map[string]string{"KEY": "VAL"},
			},
			expectedResult: Created,
			verify: func(t *testing.T, cfg *ExecutionContextConfig, path string) {
				got, exists := cfg.Servers["bar"]
				require.True(t, exists)
				require.Equal(t, []string{"--foo"}, got.RawArgs)
				require.Equal(t, map[string]string{"KEY": "VAL"}, got.RawEnv)
				fi, err := os.Stat(path)
				require.NoError(t, err)
				require.Greater(t, fi.Size(), int64(0))
			},
		},
		{
			name: "existing same",
			existing: map[string]ServerExecutionContext{
				"baz": {
					Name:    "baz",
					RawArgs: []string{"--bar"},
					RawEnv:  map[string]string{"DEBUG": "1"},
				},
			},
			input: ServerExecutionContext{
				Name:    "baz",
				RawArgs: []string{"--bar"},
				RawEnv:  map[string]string{"DEBUG": "1"},
			},
			expectedResult: Noop,
			verify: func(t *testing.T, cfg *ExecutionContextConfig, path string) {
				// File shouldn't exist since we would never have tried to write one.
				_, err := os.Stat(path)
				require.Error(t, err)
			},
		},
		{
			name: "existing updated",
			existing: map[string]ServerExecutionContext{
				"baz": {
					Name:    "baz",
					RawArgs: []string{"--bar"},
					RawEnv:  map[string]string{"DEBUG": "1"},
				},
			},
			input: ServerExecutionContext{
				Name:    "baz",
				RawArgs: []string{"--bar", "--extra"},
				RawEnv:  map[string]string{"DEBUG": "1"},
			},
			expectedResult: Updated,
			verify: func(t *testing.T, cfg *ExecutionContextConfig, path string) {
				got := cfg.Servers["baz"]
				require.Equal(t, []string{"--bar", "--extra"}, got.RawArgs)
				fi, err := os.Stat(path)
				require.NoError(t, err)
				require.Greater(t, fi.Size(), int64(0))
			},
		},
		{
			name: "existing cleared",
			existing: map[string]ServerExecutionContext{
				"baz": {
					Name:    "baz",
					RawArgs: []string{"--bar"},
					RawEnv:  map[string]string{"DEBUG": "1"},
				},
			},
			input: ServerExecutionContext{
				Name:    "baz",
				RawArgs: []string{},
				RawEnv:  map[string]string{},
			},
			expectedResult: Deleted,
			verify: func(t *testing.T, cfg *ExecutionContextConfig, path string) {
				_, exists := cfg.Servers["baz"]
				require.False(t, exists)
				fi, err := os.Stat(path)
				require.NoError(t, err)
				require.Greater(t, fi.Size(), int64(0))
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			path := filepath.Join(dir, ".config", "mcpd", "secrets.test.toml")

			cfg := &ExecutionContextConfig{
				Servers:  maps.Clone(tc.existing),
				filePath: path,
			}

			result, err := cfg.Upsert(tc.input)
			require.NoError(t, err)
			require.Equal(t, tc.expectedResult, result)
			tc.verify(t, cfg, path)
		})
	}
}

// TestGet_MatchesWithoutRegardToCase pins that a supplied name reaches the stored entry whatever its case,
// and that the entry reports the name the configuration holds.
func TestGet_MatchesWithoutRegardToCase(t *testing.T) {
	t.Parallel()

	cfg := &ExecutionContextConfig{
		Servers: map[string]ServerExecutionContext{
			"github": {
				Name:   "github",
				RawEnv: map[string]string{"TOKEN": "secret"},
			},
		},
	}

	server, ok := cfg.Get(" GitHub ")
	require.True(t, ok)
	require.Equal(t, "github", server.Name)
	require.Equal(t, map[string]string{"TOKEN": "secret"}, server.RawEnv)
}

// TestUpsert_StoresArgumentsInTheOrderGiven pins that a reordering of the same arguments is stored,
// because the position of a command-line argument carries meaning.
func TestUpsert_StoresArgumentsInTheOrderGiven(t *testing.T) {
	t.Parallel()

	// NOTE: The execution context refuses to save into a directory other users can read.
	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0o700))

	path := filepath.Join(dir, "secrets.toml")
	require.NoError(t, os.WriteFile(path, []byte("[servers.srv]\nargs = [\"alpha\", \"beta\"]\n"), 0o600))

	cfg, err := (&DefaultLoader{}).Load(path)
	require.NoError(t, err)

	srv, ok := cfg.Get("srv")
	require.True(t, ok)

	res, err := cfg.Upsert(srv.WithArgs([]string{"beta", "alpha"}))
	require.NoError(t, err)
	require.Equal(t, Updated, res)

	saved, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Contains(t, string(saved), `args = ["beta", "alpha"]`)
}

// TestUpsert_UpdatesTheEntryItFound pins that a name supplied in a different case updates the stored entry
// rather than adding a second one, because a second entry is ignored when a server starts.
func TestUpsert_UpdatesTheEntryItFound(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), ".config", "mcpd", "secrets.test.toml")

	cfg := &ExecutionContextConfig{
		Servers: map[string]ServerExecutionContext{
			"github": {
				Name:   "github",
				RawEnv: map[string]string{"TOKEN": "old"},
			},
		},
		filePath: path,
	}

	result, err := cfg.Upsert(ServerExecutionContext{
		Name:   "GitHub",
		RawEnv: map[string]string{"TOKEN": "new"},
	})
	require.NoError(t, err)
	require.Equal(t, Updated, result)

	require.Len(t, cfg.Servers, 1)
	require.Contains(t, cfg.Servers, "github")
	require.Equal(t, "github", cfg.Servers["github"].Name)
	require.Equal(t, map[string]string{"TOKEN": "new"}, cfg.Servers["github"].RawEnv)
}

// TestLoadExecutionContextConfig_VariableExpansion tests that ${VAR} references are expanded at load time.
func TestLoadExecutionContextConfig_VariableExpansion(t *testing.T) {
	// Note: Cannot use t.Parallel() because subtests use t.Setenv

	testCases := []struct {
		name     string
		content  string
		envVars  map[string]string
		expected map[string]expandedForm
	}{
		{
			name: "expand environment variables in env section",
			content: `[servers.test-server]
args = ["--port", "8080"]
[servers.test-server.env]
API_KEY = "${TEST_API_KEY}"
DB_URL = "${TEST_DB_URL}"
LITERAL = "no-expansion"`,
			envVars: map[string]string{
				"TEST_API_KEY": "secret-key-123",
				"TEST_DB_URL":  "postgres://localhost:5432/test",
			},
			expected: map[string]expandedForm{
				"test-server": {
					Name: "test-server",
					args: []string{"--port", "8080"},
					env: map[string]string{
						"API_KEY": "secret-key-123",
						"DB_URL":  "postgres://localhost:5432/test",
						"LITERAL": "no-expansion",
					},
				},
			},
		},
		{
			name: "expand environment variables in args section",
			content: `[servers.test-server]
args = ["--token", "${AUTH_TOKEN}", "--config", "${CONFIG_PATH}", "--literal", "unchanged"]
[servers.test-server.env]
DEBUG = "true"`,
			envVars: map[string]string{
				"AUTH_TOKEN":  "bearer-token-456",
				"CONFIG_PATH": "/etc/myapp/config.json",
			},
			expected: map[string]expandedForm{
				"test-server": {
					Name: "test-server",
					args: []string{
						"--token",
						"bearer-token-456",
						"--config",
						"/etc/myapp/config.json",
						"--literal",
						"unchanged",
					},
					env: map[string]string{
						"DEBUG": "true",
					},
				},
			},
		},
		{
			name: "expand variables with KEY=VALUE format in args",
			content: `[servers.test-server]
args = ["--api-key=${API_KEY}", "CONFIG_FILE=${CONFIG_FILE}", "--standalone", "${STANDALONE_VAR}"]`,
			envVars: map[string]string{
				"API_KEY":        "key-789",
				"CONFIG_FILE":    "/path/to/config",
				"STANDALONE_VAR": "standalone-value",
			},
			expected: map[string]expandedForm{
				"test-server": {
					Name: "test-server",
					args: []string{
						"--api-key=key-789",
						"CONFIG_FILE=/path/to/config",
						"--standalone",
						"standalone-value",
					},
					env: nil, // No env section in TOML means nil map
				},
			},
		},
		{
			name: "non-existent variables expand to empty string",
			content: `[servers.test-server]
args = ["--missing", "${NON_EXISTENT_VAR}", "--empty=${ANOTHER_MISSING}"]
[servers.test-server.env]
MISSING_VALUE = "${UNDEFINED_ENV_VAR}"
PRESENT_VALUE = "${DEFINED_VAR}"`,
			envVars: map[string]string{
				"DEFINED_VAR": "defined-value",
			},
			expected: map[string]expandedForm{
				"test-server": {
					Name: "test-server",
					args: []string{"--missing", "", "--empty="},
					env: map[string]string{
						"MISSING_VALUE": "",
						"PRESENT_VALUE": "defined-value",
					},
				},
			},
		},
		{
			name: "multiple servers with different expansions",
			content: `[servers.server-a]
args = ["--port", "${SERVER_A_PORT}"]
[servers.server-a.env]
SERVICE_NAME = "${SERVER_A_NAME}"

[servers.server-b]
args = ["--port", "${SERVER_B_PORT}"]
[servers.server-b.env]
SERVICE_NAME = "${SERVER_B_NAME}"`,
			envVars: map[string]string{
				"SERVER_A_PORT": "3000",
				"SERVER_A_NAME": "service-alpha",
				"SERVER_B_PORT": "4000",
				"SERVER_B_NAME": "service-beta",
			},
			expected: map[string]expandedForm{
				"server-a": {
					Name: "server-a",
					args: []string{"--port", "3000"},
					env: map[string]string{
						"SERVICE_NAME": "service-alpha",
					},
				},
				"server-b": {
					Name: "server-b",
					args: []string{"--port", "4000"},
					env: map[string]string{
						"SERVICE_NAME": "service-beta",
					},
				},
			},
		},
		{
			name: "complex variable references",
			content: `[servers.complex-server]
args = ["--url", "${PROTO}://${HOST}:${PORT}${PATH}", "--config", "${HOME}/.config/app.json"]
[servers.complex-server.env]
FULL_URL = "${PROTO}://${HOST}:${PORT}${PATH}"
HOME_CONFIG = "${HOME}/.config"`,
			envVars: map[string]string{
				"PROTO": "https",
				"HOST":  "api.example.com",
				"PORT":  "443",
				"PATH":  "/v1/api",
				"HOME":  "/home/user",
			},
			expected: map[string]expandedForm{
				"complex-server": {
					Name: "complex-server",
					args: []string{
						"--url",
						"https://api.example.com:443/v1/api",
						"--config",
						"/home/user/.config/app.json",
					},
					env: map[string]string{
						"FULL_URL":    "https://api.example.com:443/v1/api",
						"HOME_CONFIG": "/home/user/.config",
					},
				},
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Note: Cannot use t.Parallel() with t.Setenv

			// Set up environment variables.
			for k, v := range tc.envVars {
				t.Setenv(k, v)
			}

			// Create a temporary config file.
			tmpDir := t.TempDir()
			configPath := filepath.Join(tmpDir, "test-config.toml")
			err := os.WriteFile(configPath, []byte(tc.content), 0o644)
			require.NoError(t, err)

			// Load the config.
			cfg, err := loadExecutionContextConfig(configPath)
			require.NoError(t, err)
			require.NotNil(t, cfg)

			// Verify the expanded results.
			require.Equal(t, len(tc.expected), len(cfg.Servers), "Should have expected number of servers")

			for expectedName, expectedServer := range tc.expected {
				actualServer, exists := cfg.Servers[expectedName]
				require.True(t, exists, "Server %s should exist", expectedName)

				// Check server name.
				require.Equal(t, expectedServer.Name, actualServer.Name, "Server name should match")

				// Check args.
				require.Equal(
					t,
					expectedServer.args,
					actualServer.Args(),
					"Args should be expanded correctly for server %s",
					expectedName,
				)

				// Check env vars.
				require.Equal(
					t,
					expectedServer.env,
					actualServer.Env(),
					"Env vars should be expanded correctly for server %s",
					expectedName,
				)
			}
		})
	}
}

// TestLoadExecutionContextConfig_NoExpansionWhenNoVars tests that files without variables work normally.
func TestLoadExecutionContextConfig_NoExpansionWhenNoVars(t *testing.T) {
	t.Parallel()

	content := `[servers.simple-server]
args = ["--port", "3000", "--debug"]
[servers.simple-server.env]
NODE_ENV = "development"
DEBUG = "true"`

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "simple-config.toml")
	err := os.WriteFile(configPath, []byte(content), 0o644)
	require.NoError(t, err)

	cfg, err := loadExecutionContextConfig(configPath)
	require.NoError(t, err)
	require.NotNil(t, cfg)

	expected := map[string]ServerExecutionContext{
		"simple-server": ServerExecutionContext{Name: "simple-server"}.
			WithArgs([]string{"--port", "3000", "--debug"}).
			WithEnv(map[string]string{
				"NODE_ENV": "development",
				"DEBUG":    "true",
			}),
	}

	require.Equal(t, expected, cfg.Servers)
}

func TestLoadExecutionContextConfig_UndefinedVariables(t *testing.T) {
	t.Parallel()

	content := `[servers.test-server]
args = ["--token", "${UNDEFINED_TOKEN}", "--config=${UNDEFINED_CONFIG_PATH}"]
[servers.test-server.env]
API_KEY = "${UNDEFINED_API_KEY}"
DATABASE_URL = "${UNDEFINED_DB_URL}"`

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "undefined-vars-config.toml")
	err := os.WriteFile(configPath, []byte(content), 0o644)
	require.NoError(t, err)

	// Deliberately NOT setting any environment variables
	cfg, err := loadExecutionContextConfig(configPath)
	require.NoError(t, err)
	require.NotNil(t, cfg)

	server, exists := cfg.Servers["test-server"]
	require.True(t, exists, "test-server should exist")

	// All undefined variables should expand to empty strings
	require.Equal(
		t,
		[]string{"--token", "", "--config="},
		server.Args(),
		"Undefined vars in args should expand to empty strings",
	)
	require.Equal(t, map[string]string{
		"API_KEY":      "",
		"DATABASE_URL": "",
	}, server.Env(), "Undefined vars in env should expand to empty strings")
}

// TestLoadExecutionContextConfig_EmptyFile tests loading an empty config file.
func TestLoadExecutionContextConfig_EmptyFile(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "empty-config.toml")
	err := os.WriteFile(configPath, []byte(""), 0o644)
	require.NoError(t, err)

	cfg, err := loadExecutionContextConfig(configPath)
	require.NoError(t, err)
	require.NotNil(t, cfg)
	require.Empty(t, cfg.Servers, "Empty file should result in no servers")
}

// TestGet_ResolvesOneEntryForTwoKeysSharingOneNameKey pins that a file holding two keys that share one
// name key resolves to the same entry on every call, and that an exact name selects its own entry.
func TestGet_ResolvesOneEntryForTwoKeysSharingOneNameKey(t *testing.T) {
	t.Parallel()

	cfg := &ExecutionContextConfig{
		Servers: map[string]ServerExecutionContext{
			"github": {Name: "github", RawEnv: map[string]string{"TOKEN": "lower"}},
			"GitHub": {Name: "GitHub", RawEnv: map[string]string{"TOKEN": "mixed"}},
		},
	}

	// Map iteration order is randomized, so one pass cannot show a lookup to be stable.
	for range 50 {
		srv, ok := cfg.Get("github")
		require.True(t, ok)
		require.Equal(t, "github", srv.Name)

		srv, ok = cfg.Get("GitHub")
		require.True(t, ok)
		require.Equal(t, "GitHub", srv.Name)

		srv, ok = cfg.Get("GITHUB")
		require.True(t, ok)
		require.Equal(t, "GitHub", srv.Name)
	}
}

// TestUpsert_WritesToTheEntryGetReturns pins that a read and the write that follows it reach one entry,
// so a value cannot be written over a second entry holding the same name key.
func TestUpsert_WritesToTheEntryGetReturns(t *testing.T) {
	t.Parallel()

	for range 50 {
		dir := t.TempDir()
		require.NoError(t, os.Chmod(dir, 0o700))

		cfg := &ExecutionContextConfig{
			filePath: filepath.Join(dir, "secrets.toml"),
			Servers: map[string]ServerExecutionContext{
				"github": {Name: "github", RawEnv: map[string]string{"TOKEN": "lower"}},
				"GitHub": {Name: "GitHub", RawEnv: map[string]string{"TOKEN": "mixed"}},
			},
		}

		srv, ok := cfg.Get("github")
		require.True(t, ok)

		working := maps.Clone(srv.RawEnv)
		working["ADDED"] = "value"

		_, err := cfg.Upsert(srv.WithEnv(working))
		require.NoError(t, err)

		require.Equal(t, map[string]string{"TOKEN": "lower", "ADDED": "value"}, cfg.Servers["github"].RawEnv)
		require.Equal(t, map[string]string{"TOKEN": "mixed"}, cfg.Servers["GitHub"].RawEnv)
	}
}

// TestKey_SelectsAStoredKeyHeldExactly pins that every stored key selects itself, so a read and the write
// that follows it reach one entry whatever spelling the file holds.
func TestKey_SelectsAStoredKeyHeldExactly(t *testing.T) {
	t.Parallel()

	cfg := &ExecutionContextConfig{
		Servers: map[string]ServerExecutionContext{
			" github": {Name: " github"},
			"github":  {Name: "github"},
			"GitHub":  {Name: "GitHub"},
			"time":    {Name: "time"},
		},
	}

	// NOTE: The fixture must hold a name both with and without surrounding whitespace, or trimming the
	// supplied name first would satisfy every case.
	require.Contains(t, cfg.Servers, " github")
	require.Contains(t, cfg.Servers, "github")

	for stored := range cfg.Servers {
		require.Equal(t, stored, cfg.key(stored), "a stored key must select itself")
	}
}

// TestUpsert_WritesToTheEntryGetReturnsForAPaddedKey pins that a read and the write that follows it reach
// one entry when the file holds a name both with and without surrounding whitespace.
func TestUpsert_WritesToTheEntryGetReturnsForAPaddedKey(t *testing.T) {
	t.Parallel()

	for range 50 {
		dir := t.TempDir()
		require.NoError(t, os.Chmod(dir, 0o700))

		cfg := &ExecutionContextConfig{
			filePath: filepath.Join(dir, "secrets.toml"),
			Servers: map[string]ServerExecutionContext{
				" github": {Name: " github", RawEnv: map[string]string{"TOKEN": "padded"}},
				"github":  {Name: "github", RawEnv: map[string]string{"TOKEN": "plain"}},
			},
		}

		srv, ok := cfg.Get("GITHUB")
		require.True(t, ok)

		working := maps.Clone(srv.RawEnv)
		working["ADDED"] = "value"

		_, err := cfg.Upsert(srv.WithEnv(working))
		require.NoError(t, err)

		require.Equal(t, map[string]string{"TOKEN": "padded", "ADDED": "value"}, cfg.Servers[" github"].RawEnv)
		require.Equal(t, map[string]string{"TOKEN": "plain"}, cfg.Servers["github"].RawEnv)
	}
}

// TestGet_SelectsAStoredKeyHeldExactly pins that a name a stored key holds exactly reaches that key, in a
// file that also holds its trimmed sibling.
func TestGet_SelectsAStoredKeyHeldExactly(t *testing.T) {
	t.Parallel()

	cfg := &ExecutionContextConfig{
		Servers: map[string]ServerExecutionContext{
			" github": {Name: " github", RawEnv: map[string]string{"TOKEN": "padded"}},
			"github":  {Name: "github", RawEnv: map[string]string{"TOKEN": "plain"}},
		},
	}

	got, ok := cfg.Get(" github")
	require.True(t, ok)
	require.Equal(t, " github", got.Name)
	require.Equal(t, "padded", got.RawEnv["TOKEN"])
}
