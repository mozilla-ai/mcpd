//go:build unix

package files

import (
	"fmt"
	"io/fs"
	"os"
	"syscall"

	"github.com/mozilla-ai/mcpd/internal/perms"
)

// VerifiesDirPrivacy reports whether this platform can verify that a directory is private to the
// effective user.
const VerifiesDirPrivacy = true

// checkSecureDirInfo returns an error that wraps errUnsafeDir unless info describes a directory
// with mode perms.SecureDir that the effective user owns.
func checkSecureDirInfo(dir string, info fs.FileInfo) error {
	if info.Mode().Type() != fs.ModeDir {
		return fmt.Errorf("%w: '%s' is not a directory", errUnsafeDir, dir)
	}

	if perm := info.Mode().Perm(); perm != perms.SecureDir {
		return fmt.Errorf("%w: '%s' has mode %#o, want %#o", errUnsafeDir, dir, perm, perms.SecureDir)
	}

	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("%w: the owner of '%s' is not available", errUnsafeDir, dir)
	}

	if euid := os.Geteuid(); int(st.Uid) != euid {
		return fmt.Errorf("%w: '%s' has owner UID %d, want %d", errUnsafeDir, dir, st.Uid, euid)
	}

	return nil
}

// makeDirPrivate gives dir the mode perms.SecureDir and reports whether dir is then a directory
// private to the effective user. Every error wraps errUnsafeDir, because a step that does not
// complete leaves the directory unproven rather than proven unsafe.
//
// NOTE: Mkdir masks its mode argument with the umask, so a umask that clears an owner bit would
// otherwise leave a directory nothing can use. Mkdir never grants more than it is asked for, so
// setting the mode here only restores owner bits.
//
// NOTE: The mode is set and read through one file descriptor opened without following a symbolic
// link, so the directory this changes is the directory it checks. Resolving dir a second time
// would let another user redirect the change to a path of their choosing.
func makeDirPrivate(dir string) error {
	f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return fmt.Errorf("%w: could not open '%s': %w", errUnsafeDir, dir, err)
	}
	defer func() { _ = f.Close() }()

	if err := f.Chmod(perms.SecureDir); err != nil {
		return fmt.Errorf("%w: could not set the mode of '%s': %w", errUnsafeDir, dir, err)
	}

	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("%w: could not stat '%s': %w", errUnsafeDir, dir, err)
	}

	return checkSecureDirInfo(dir, info)
}
