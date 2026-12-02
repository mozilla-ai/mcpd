//go:build darwin

package plugin

import (
	"errors"
	"fmt"

	"golang.org/x/sys/unix"
)

// peerCredFromFD reads the peer credentials of the unix socket fd with
// LOCAL_PEERCRED and LOCAL_PEERPID.
//
// NOTE: GetsockoptXucred does not check how many bytes the kernel wrote, and XUCRED_VERSION is 0,
// so an unwritten structure cannot be told apart from a valid one by its version. A kernel that
// reported success without writing would yield UID 0, which only matters where mcpd runs as root.
func peerCredFromFD(fd uintptr) (peerCred, error) {
	xucred, err := unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	if err != nil {
		return peerCred{}, fmt.Errorf("getsockopt LOCAL_PEERCRED: %w", err)
	}
	if xucred == nil {
		return peerCred{}, errors.New("getsockopt LOCAL_PEERCRED returned no credentials")
	}

	pid, err := unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID)
	if err != nil {
		return peerCred{}, fmt.Errorf("getsockopt LOCAL_PEERPID: %w", err)
	}

	return peerCred{uid: int(xucred.Uid), pid: pid}, nil
}
