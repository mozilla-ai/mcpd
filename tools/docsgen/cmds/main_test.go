//go:build docsgen_cli
// +build docsgen_cli

package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mozilla-ai/mcpd/cmd"
	internalcmd "github.com/mozilla-ai/mcpd/internal/cmd"
	"github.com/mozilla-ai/mcpd/internal/files"
	"github.com/mozilla-ai/mcpd/internal/flags"
)

// flagUsageLineForTest returns the generated usage line that documents the named flag.
// It fails the test when no page line documents that flag.
func flagUsageLineForTest(t *testing.T, content string, flagName string) string {
	t.Helper()

	prefix := "--" + flagName + " "
	for line := range strings.Lines(content) {
		if strings.HasPrefix(strings.TrimSpace(line), prefix) {
			return line
		}
	}
	t.Fatalf("generated page documents no flag named '%s'", flagName)

	return ""
}

func TestGeneratedDocsUsePortablePaths(t *testing.T) {
	tests := []struct {
		name string

		// setup applies the environment overrides for the case, over a cleared baseline.
		setup func(t *testing.T)
	}{
		{
			name: "home",
		},
		{
			name: "xdg",
			setup: func(t *testing.T) {
				t.Setenv(files.EnvVarXDGConfigHome, filepath.Join(t.TempDir(), "custom-config"))
				t.Setenv(files.EnvVarXDGCacheHome, filepath.Join(t.TempDir(), "custom-cache"))
			},
		},
		{
			name: "runtime override",
			setup: func(t *testing.T) {
				t.Setenv(flags.EnvRuntimeFile, filepath.Join(t.TempDir(), "custom-secrets.toml"))
			},
		},
		{
			name: "short runtime override",
			setup: func(t *testing.T) {
				t.Setenv(flags.EnvRuntimeFile, "a")
			},
		},
		{
			name: "config override",
			setup: func(t *testing.T) {
				t.Setenv(flags.EnvVarConfigFile, filepath.Join(t.TempDir(), "custom-config.toml"))
			},
		},
		{
			name: "log level override",
			setup: func(t *testing.T) {
				t.Setenv(flags.EnvVarLogLevel, "debug")
			},
		},
		{
			name: "log override",
			setup: func(t *testing.T) {
				t.Setenv(flags.EnvVarLogPath, filepath.Join(t.TempDir(), "custom.log"))
			},
		},
		{
			name: "all overrides",
			setup: func(t *testing.T) {
				t.Setenv(flags.EnvRuntimeFile, filepath.Join(t.TempDir(), "custom-secrets.toml"))
				t.Setenv(flags.EnvVarConfigFile, filepath.Join(t.TempDir(), "custom-config.toml"))
				t.Setenv(flags.EnvVarLogLevel, "debug")
				t.Setenv(flags.EnvVarLogPath, filepath.Join(t.TempDir(), "custom.log"))
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			for _, name := range []string{
				files.EnvVarXDGCacheHome,
				files.EnvVarXDGConfigHome,
				flags.EnvRuntimeFile,
				flags.EnvVarConfigFile,
				flags.EnvVarLogLevel,
				flags.EnvVarLogPath,
			} {
				t.Setenv(name, "")
			}
			if tc.setup != nil {
				tc.setup(t)
			}

			root, err := cmd.NewRootCmd(&cmd.RootCmd{BaseCmd: &internalcmd.BaseCmd{}})
			require.NoError(t, err)
			runtimePath := root.PersistentFlags().Lookup(flags.FlagNameRuntimeFile).DefValue
			require.NotEmpty(t, runtimePath)

			search, _, err := root.Find([]string{"search"})
			require.NoError(t, err)
			cachePath := search.Flags().Lookup("cache-dir").DefValue
			require.NotEmpty(t, cachePath)

			runtimeEnv := os.Getenv(flags.EnvRuntimeFile)
			configEnv := os.Getenv(flags.EnvVarConfigFile)
			logLevelEnv := os.Getenv(flags.EnvVarLogLevel)
			logEnv := os.Getenv(flags.EnvVarLogPath)
			require.NoError(t, generate())

			pages, err := filepath.Glob("docs/commands/*.md")
			require.NoError(t, err)
			require.NotEmpty(t, pages)
			for _, page := range pages {
				content, err := os.ReadFile(page)
				require.NoError(t, err)
				for _, local := range []string{runtimePath, cachePath, configEnv, logEnv} {
					if local == "" {
						continue
					}
					require.NotContains(t, string(content), strconv.Quote(local), page)
					// A description can embed a path unquoted, so check the raw form too.
					// Only an absolute path names a machine, so a relative override is not a leak.
					if filepath.IsAbs(local) {
						require.NotContains(t, string(content), local, page)
					}
				}
				require.Contains(t, string(content), `default "~/.config/mcpd/secrets.dev.toml"`, page)
				require.Contains(t, string(content), `default ".mcpd.toml"`, page)
				// An absolute default for the log path would name the generating machine.
				logPathUsage := flagUsageLineForTest(t, string(content), flags.FlagNameLogPath)
				require.NotContains(t, logPathUsage, "(default", page)
				logLevelUsage := flagUsageLineForTest(t, string(content), flags.FlagNameLogLevel)
				require.Contains(t, logLevelUsage, "(default "+strconv.Quote(flags.DefaultLogLevel)+")", page)
			}
			for _, name := range []string{"list", "set", "clear", "remove"} {
				content, err := os.ReadFile("docs/commands/mcpd_config_volumes_" + name + ".md")
				require.NoError(t, err)
				require.Contains(t, string(content), "(e.g. ~/.config/mcpd/secrets.dev.toml)")
			}

			for _, name := range []string{"mcpd_add", "mcpd_search", "mcpd_config_tools_list", "mcpd_config_tools_set"} {
				content, err := os.ReadFile("docs/commands/" + name + ".md")
				require.NoError(t, err)
				require.Contains(t, string(content), `default "~/.cache/mcpd/registries"`)
			}

			// Normal CLI help still resolves the caller's runtime path.
			t.Setenv(flags.EnvRuntimeFile, runtimeEnv)
			t.Setenv(flags.EnvVarConfigFile, configEnv)
			t.Setenv(flags.EnvVarLogLevel, logLevelEnv)
			t.Setenv(flags.EnvVarLogPath, logEnv)
			root, err = cmd.NewRootCmd(&cmd.RootCmd{BaseCmd: &internalcmd.BaseCmd{}})
			require.NoError(t, err)
			require.Equal(t, runtimePath, root.PersistentFlags().Lookup(flags.FlagNameRuntimeFile).DefValue)
			require.Contains(t, root.PersistentFlags().FlagUsages(), strconv.Quote(runtimePath))
			if configEnv != "" {
				require.Equal(t, configEnv, root.PersistentFlags().Lookup(flags.FlagNameConfigFile).DefValue)
				require.Contains(t, root.PersistentFlags().FlagUsages(), strconv.Quote(configEnv))
			}
			if logEnv != "" {
				require.Equal(t, logEnv, root.PersistentFlags().Lookup(flags.FlagNameLogPath).DefValue)
				require.Contains(t, root.PersistentFlags().FlagUsages(), strconv.Quote(logEnv))
			}
			if logLevelEnv != "" {
				level := root.PersistentFlags().Lookup(flags.FlagNameLogLevel).DefValue
				require.Equal(t, strings.ToUpper(logLevelEnv), level)
			}
			search, _, err = root.Find([]string{"search"})
			require.NoError(t, err)
			require.Equal(t, cachePath, search.Flags().Lookup("cache-dir").DefValue)
			require.Contains(t, search.Flags().FlagUsages(), strconv.Quote(cachePath))
		})
	}
}
