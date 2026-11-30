//go:build !unix

package files

// VerifiesDirPrivacy reports whether this platform can verify that a directory is private to the
// effective user.
const VerifiesDirPrivacy = false

// makeDirPrivate reports that dir is private to the effective user.
//
// NOTE: This platform has no POSIX mode or owner to set and compare, and Go synthesizes a
// directory mode of 0777 here, so this does nothing and always succeeds. A real check needs the
// platform's access control lists.
func makeDirPrivate(_ string) error {
	return nil
}
