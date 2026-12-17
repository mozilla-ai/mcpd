//go:build docsgen_cli
// +build docsgen_cli

package main

import (
	"fmt"
	"os"
	"path"

	"github.com/hashicorp/go-hclog"
	"github.com/spf13/cobra"
	"github.com/spf13/cobra/doc"

	"github.com/mozilla-ai/mcpd/cmd"
	internalcmd "github.com/mozilla-ai/mcpd/internal/cmd"
	"github.com/mozilla-ai/mcpd/internal/files"
	"github.com/mozilla-ai/mcpd/internal/flags"
	"github.com/mozilla-ai/mcpd/internal/registry/options"
)

const (
	// docsPath is the path to the commands documentation, relative to the repository root.
	docsPath = "./docs/commands/"

	// homeDir stands in for the reader's home directory in a generated page.
	homeDir = "~"

	// xdgCacheDirName is the cache directory the XDG Base Directory Specification
	// falls back to below the home directory.
	xdgCacheDirName = ".cache"

	// xdgConfigDirName is the configuration directory the XDG Base Directory
	// Specification falls back to below the home directory.
	xdgConfigDirName = ".config"
)

// generate writes a Markdown page for every command into docsPath, replacing whatever
// is already there.
//
// NOTE: It rewrites the environment that the flag defaults are read from, so it must
// not run in a process that goes on to serve the CLI.
func generate() error {
	// A command description is built from flags.RuntimeFile when the command tree is
	// constructed, so the portable value has to be in place before that happens.
	portableRuntimeFile := path.Join(homeDir, xdgConfigDirName, files.AppDirName(), flags.DefaultRuntimeVarsFile)
	if err := os.Setenv(flags.EnvRuntimeFile, portableRuntimeFile); err != nil {
		return fmt.Errorf("could not set the runtime file path: %w", err)
	}

	for _, name := range []string{flags.EnvVarConfigFile, flags.EnvVarLogLevel, flags.EnvVarLogPath} {
		if err := os.Unsetenv(name); err != nil {
			return fmt.Errorf("could not clear the local override in '%s': %w", name, err)
		}
	}

	rootCmd, err := cmd.NewRootCmd(&cmd.RootCmd{BaseCmd: &internalcmd.BaseCmd{}})
	if err != nil {
		return fmt.Errorf("could not create the root command: %w", err)
	}
	usePortableCachePath(rootCmd)

	if err := os.RemoveAll(docsPath); err != nil {
		return fmt.Errorf("could not clear the docs directory '%s': %w", docsPath, err)
	}

	if err := os.MkdirAll(docsPath, 0o755); err != nil {
		return fmt.Errorf("could not create the docs directory '%s': %w", docsPath, err)
	}

	if err := doc.GenMarkdownTree(rootCmd, docsPath); err != nil {
		return fmt.Errorf("could not write the command pages: %w", err)
	}

	return nil
}

// main assumes it is run from the repository root.
func main() {
	logger := hclog.New(&hclog.LoggerOptions{
		Name:   "mcpd.docsgen",
		Level:  hclog.Info,
		Output: os.Stderr,
	})

	if err := generate(); err != nil {
		logger.Error("failed to generate CLI docs", "error", err)
		os.Exit(1)
	}

	logger.Info("CLI docs generated", "path", docsPath)
}

// usePortableCachePath replaces the resolved cache directory default with a portable
// path, on the given command and on every command below it.
//
// NOTE: This runs after the command tree is built, which is sound only because no
// description is built from the cache directory.
func usePortableCachePath(command *cobra.Command) {
	if flag := command.Flags().Lookup("cache-dir"); flag != nil {
		flag.DefValue = path.Join(homeDir, xdgCacheDirName, files.AppDirName(), options.CacheDirName)
	}
	for _, child := range command.Commands() {
		usePortableCachePath(child)
	}
}
