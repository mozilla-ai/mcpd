//go:build !linux && !darwin

package plugin

// peerCredFromFD reports that this platform cannot identify the peer of a unix socket.
func peerCredFromFD(uintptr) (peerCred, error) {
	return peerCred{}, errNoPeerCred
}
