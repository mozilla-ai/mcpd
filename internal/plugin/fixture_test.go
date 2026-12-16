package plugin

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
)

// fixtureModeHealthy is the fixture plugin mode that serves the plugin protocol normally.
// It mirrors the mode constant of the same value in testdata/fixtureplugin/main.go.
const fixtureModeHealthy = "healthy"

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

// skipIfShort skips an integration test under -short, since each one compiles and spawns
// a real plugin binary.
func skipIfShort(t *testing.T) {
	t.Helper()

	if testing.Short() {
		t.Skip("skipping plugin process integration test in -short mode")
	}
}
