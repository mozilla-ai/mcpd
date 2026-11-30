//go:build linux

package plugin

import (
	"errors"
	"fmt"

	"golang.org/x/sys/unix"
)

// peerCredFromFD reads the peer credentials of the unix socket fd with SO_PEERCRED.
func peerCredFromFD(fd uintptr) (peerCred, error) {
	ucred, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	if err != nil {
		return peerCred{}, fmt.Errorf("getsockopt SO_PEERCRED: %w", err)
	}
	if ucred == nil {
		return peerCred{}, errors.New("getsockopt SO_PEERCRED returned no credentials")
	}
	return peerCred{uid: int(ucred.Uid), pid: int(ucred.Pid)}, nil
}
