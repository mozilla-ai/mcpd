//go:build unix

package files

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mozilla-ai/mcpd/internal/perms"
)

// testUmaskHelperEnv makes the test binary run runTestUmaskHelper instead of the tests.
const testUmaskHelperEnv = "MCPD_TEST_UMASK_HELPER"

// fakeModeInfo reports a replacement mode for the file information it embeds.
type fakeModeInfo struct {
	fs.FileInfo
	mode fs.FileMode
}

// fakeSysInfo reports replacement owner data for the file information it embeds.
type fakeSysInfo struct {
	fs.FileInfo
	sys any
}

func (i fakeModeInfo) Mode() fs.FileMode { return i.mode }

func (i fakeSysInfo) Sys() any { return i.sys }

func TestCheckSecureDirInfo(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	mkdir := func(name string, perm fs.FileMode) string {
		path := filepath.Join(root, name)
		require.NoError(t, os.Mkdir(path, perms.SecureDir))
		require.NoError(t, os.Chmod(path, perm))
		return path
	}
	lstat := func(path string) fs.FileInfo {
		info, err := os.Lstat(path)
		require.NoError(t, err)
		return info
	}

	privateDir := mkdir("private", 0o700)
	restrictedDir := mkdir("restricted", 0o500)
	openDir := mkdir("open", 0o750)
	link := filepath.Join(root, "link")
	require.NoError(t, os.Symlink(privateDir, link))
	file := filepath.Join(root, "file")
	require.NoError(t, os.WriteFile(file, nil, perms.SecureFile))
	require.NoError(t, os.Chmod(file, 0o700))

	otherOwner := *lstat(privateDir).Sys().(*syscall.Stat_t)
	otherOwner.Uid++

	tests := []struct {
		name    string
		info    fs.FileInfo
		wantErr string
	}{
		{name: "private directory", info: lstat(privateDir)},
		{name: "more restrictive directory", info: lstat(restrictedDir), wantErr: "mode 0500"},
		{name: "group bits set", info: lstat(openDir), wantErr: "mode 0750"},
		{
			name:    "world bits set",
			info:    fakeModeInfo{FileInfo: lstat(privateDir), mode: fs.ModeDir | 0o777},
			wantErr: "mode 0777",
		},
		{name: "symlink to private directory", info: lstat(link), wantErr: "not a directory"},
		{name: "regular file", info: lstat(file), wantErr: "not a directory"},
		{name: "other owner", info: fakeSysInfo{FileInfo: lstat(privateDir), sys: &otherOwner}, wantErr: "owner UID"},
		{name: "no owner data", info: fakeSysInfo{FileInfo: lstat(privateDir), sys: nil}, wantErr: "owner"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := checkSecureDirInfo("dir", tc.info)
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, errUnsafeDir)
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}

// TestMakeDirPrivate_DoesNotFollowASymlink covers the case where another user replaces the
// directory with a symbolic link between creation and the check. Setting the mode by name would
// change the target instead.
func TestMakeDirPrivate_DoesNotFollowASymlink(t *testing.T) {
	t.Parallel()

	root := t.TempDir()

	target := filepath.Join(root, "target")
	require.NoError(t, os.Mkdir(target, perms.RegularDir))
	require.NoError(t, os.Chmod(target, perms.RegularDir))

	link := filepath.Join(root, "link")
	require.NoError(t, os.Symlink(target, link))

	require.ErrorIs(t, makeDirPrivate(link), errUnsafeDir)

	info, err := os.Lstat(target)
	require.NoError(t, err)
	require.Equal(t, perms.RegularDir, info.Mode().Perm(),
		"the mode of the symlink target must not change")
}

func TestSecureTempDir_UsesSecureDirMode(t *testing.T) {
	t.Parallel()

	dir, err := SecureTempDir(t.TempDir(), "mcpd-test-*")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	info, err := os.Lstat(dir)
	require.NoError(t, err)
	require.Equal(t, perms.SecureDir, info.Mode().Perm())
}

func TestSecureTempDir_RemovesDirectoryThatFailsACheck(t *testing.T) {
	t.Parallel()

	parent := t.TempDir()

	var checked string
	makePrivate := func(name string) error {
		checked = name
		return fmt.Errorf("%w: '%s' has mode 0755", errUnsafeDir, name)
	}

	dir, err := secureTempDir(parent, "mcpd-test-*", makePrivate)
	require.ErrorIs(t, err, errUnsafeDir)
	require.ErrorContains(t, err, "0755")
	require.Empty(t, dir)

	require.NotEmpty(t, checked, "the check must read the created directory")
	_, statErr := os.Lstat(checked)
	require.ErrorIs(t, statErr, fs.ErrNotExist, "a directory that fails a check must be removed")
}

func TestSecureTempDir_ReturnsTheCheckError(t *testing.T) {
	t.Parallel()

	parent := t.TempDir()

	makePrivate := func(string) error { return fs.ErrPermission }

	dir, err := secureTempDir(parent, "mcpd-test-*", makePrivate)
	require.ErrorIs(t, err, fs.ErrPermission)
	require.Empty(t, dir)

	entries, readErr := os.ReadDir(parent)
	require.NoError(t, readErr)
	require.Empty(t, entries, "a directory that cannot be checked must be removed")
}

func TestMain(m *testing.M) {
	if os.Getenv(testUmaskHelperEnv) == "1" {
		os.Exit(runTestUmaskHelper())
	}

	os.Exit(m.Run())
}

// runTestUmaskHelper runs in the helper process under a umask that clears an owner bit.
// It prints the mode of the directory SecureTempDir returns, or the error.
func runTestUmaskHelper() int {
	syscall.Umask(0o177)

	dir, err := SecureTempDir(os.TempDir(), "mcpd-umask-test-*")
	if err != nil {
		fmt.Printf("error=%v\n", err)
		return 0
	}
	defer func() { _ = os.RemoveAll(dir) }()

	info, err := os.Lstat(dir)
	if err != nil {
		fmt.Printf("error=%v\n", err)
		return 0
	}
	fmt.Printf("mode=%#o\n", info.Mode().Perm())

	return 0
}

// TestSecureTempDir_IgnoresARestrictiveUmask runs in a helper process, because the umask belongs
// to the process and the other tests in this package run in parallel.
func TestSecureTempDir_IgnoresARestrictiveUmask(t *testing.T) {
	t.Parallel()

	self, err := os.Executable()
	require.NoError(t, err)

	cmd := exec.Command(self)
	cmd.Env = append(os.Environ(), testUmaskHelperEnv+"=1")
	out, err := cmd.Output()
	require.NoError(t, err)

	require.Equal(t, fmt.Sprintf("mode=%#o\n", perms.SecureDir), string(out),
		"a umask that clears an owner bit must not change the directory mode")
}
