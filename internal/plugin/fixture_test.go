package plugin

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mozilla-ai/mcpd/internal/config"
)

// The fixture plugin modes mirror the mode constants in testdata/fixtureplugin/main.go.
// The value is baked into each fixture binary at build time via -ldflags "-X main.mode=...".
const (
	fixtureModeCheckReadyFail               = "checkready-fail"
	fixtureModeCheckReadyFailWithDescendant = "checkready-fail-with-descendant"
	fixtureModeConfigureFail                = "configure-fail"
	fixtureModeHealthy                      = "healthy"
)

// buildFixturePlugin compiles testdata/fixtureplugin into a directory removed when the test ends,
// with mode baked in via -ldflags, and returns the binary's path.
// Each test builds the one binary it uses, so no test pays for another's compile.
//
// NOTE: On Windows the binary needs an extension listed in PATHEXT, because that is how
// executable discovery recognizes it. The name the plugin is then discovered under has that
// extension removed, so a caller that configures the plugin by name must use fixturePluginName.
func buildFixturePlugin(t *testing.T, mode string) string {
	t.Helper()

	srcDir, err := filepath.Abs("testdata/fixtureplugin")
	require.NoError(t, err, "resolving fixture plugin source dir")

	// t.TempDir is unique per test, which keeps the path unique even when parallel tests
	// build the same mode.
	binaryPath := filepath.Join(t.TempDir(), "fixture-"+mode+fixtureBinaryExt())

	cmd := exec.Command("go", "build", "-ldflags", "-X main.mode="+mode, "-o", binaryPath, srcDir)
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "building fixture plugin in mode %q:\n%s", mode, output)

	return binaryPath
}

// fixtureBinaryExt returns the file extension a built fixture plugin needs on this platform.
func fixtureBinaryExt() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}

	return ""
}

// fixturePluginName returns the name executable discovery registers binaryPath under,
// which is the name a plugin configuration entry has to carry.
func fixturePluginName(binaryPath string) string {
	return strings.TrimSuffix(filepath.Base(binaryPath), fixtureBinaryExt())
}

// newTestManagerWithPlugin returns a Manager that StartPlugins can use. Its configuration has
// one authentication plugin: the binary at binaryPath. A cleanup calls StopPlugins.
func newTestManagerWithPlugin(t *testing.T, binaryPath string) *Manager {
	t.Helper()

	return newTestManagerWithConfig(t, &config.PluginConfig{
		Dir: filepath.Dir(binaryPath),
		Authentication: []config.PluginEntry{{
			Name:  fixturePluginName(binaryPath),
			Flows: []config.Flow{config.FlowRequest},
		}},
	})
}

// skipIfShort skips an integration test under -short, since each one compiles and spawns
// a real plugin binary.
func skipIfShort(t *testing.T) {
	t.Helper()

	if testing.Short() {
		t.Skip("skipping plugin process integration test in -short mode")
	}
}

// testSocketDir returns the current socket directory of m, or an empty string if m has none.
func testSocketDir(t *testing.T, m *Manager) string {
	t.Helper()

	m.mu.RLock()
	defer m.mu.RUnlock()

	return m.socketDir
}
