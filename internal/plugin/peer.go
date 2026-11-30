package plugin

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"syscall"

	"github.com/hashicorp/go-hclog"
)

var (
	// errNoPeerCred is returned when the platform cannot identify the peer of a unix socket.
	errNoPeerCred = errors.New("the platform cannot identify a unix socket peer")

	// errPeerIdentity is returned when the process on the other end of a plugin socket
	// does not run as the same user as mcpd, or when mcpd cannot read its credentials.
	errPeerIdentity = errors.New("plugin socket peer failed the identity check")
)

// peerCred holds the credentials of the process on the other end of a unix socket.
type peerCred struct {
	// uid is the effective user ID of the peer process.
	uid int

	// pid is the process ID of the peer process, or 0 where the platform cannot report one.
	// It is recorded for diagnostics and takes no part in the identity check.
	pid int
}

// peerDialer connects to a plugin socket and checks the peer identity on each connection.
type peerDialer struct {
	logger hclog.Logger

	// path is the socket path that mcpd gave to the plugin.
	path string

	// wantUID is the effective UID of mcpd.
	wantUID int

	// warnOnce reports a platform that cannot identify a peer, for the first connection only.
	warnOnce sync.Once
}

// newPeerDialer returns a peerDialer for the plugin that listens at path.
func newPeerDialer(logger hclog.Logger, path string) *peerDialer {
	return &peerDialer{
		logger:  logger,
		path:    path,
		wantUID: os.Geteuid(),
	}
}

// contextDialer is dial for grpc.WithContextDialer.
// It ignores the address from gRPC and uses the recorded socket path.
func (d *peerDialer) contextDialer(ctx context.Context, _ string) (net.Conn, error) {
	return d.dial(ctx)
}

// dial connects to the plugin socket and checks the peer identity.
// If the check fails, dial closes the connection, logs a warning and
// returns an error that wraps errPeerIdentity.
func (d *peerDialer) dial(ctx context.Context) (net.Conn, error) {
	var nd net.Dialer
	conn, err := nd.DialContext(ctx, networkUnix, d.path)
	if err != nil {
		return nil, err
	}

	cred, err := readPeerCred(conn)
	if errors.Is(err, errNoPeerCred) {
		// This platform cannot identify the peer, so the private socket directory is the only
		// protection. Refusing here would stop every plugin from running.
		d.warnOnce.Do(func() {
			d.logger.Warn("cannot check the plugin socket peer on this platform", "path", d.path)
		})
		return conn, nil
	}
	if err != nil {
		d.discard(conn)
		d.logger.Warn("cannot check the plugin socket peer", "path", d.path, "error", err)
		return nil, err
	}

	if err := checkPeer(cred, d.wantUID); err != nil {
		d.discard(conn)
		d.logger.Warn("refused the plugin socket peer",
			"path", d.path,
			"peer_uid", cred.uid,
			"peer_pid", cred.pid,
			"error", err,
		)
		return nil, err
	}

	return conn, nil
}

// discard closes a connection the dialer will not return and logs a close failure.
func (d *peerDialer) discard(conn net.Conn) {
	if err := conn.Close(); err != nil {
		d.logger.Warn("failed to close the plugin connection", "path", d.path, "error", err)
	}
}

// checkPeer returns nil when the peer runs as wantUID, and otherwise an error that wraps
// errPeerIdentity and names the peer.
func checkPeer(peer peerCred, wantUID int) error {
	if peer.uid != wantUID {
		return fmt.Errorf("%w: peer UID %d, PID %d: the peer UID is not %d",
			errPeerIdentity, peer.uid, peer.pid, wantUID)
	}

	return nil
}

// readPeerCred reads the peer credentials of a unix socket connection from the kernel.
// It returns errNoPeerCred when the platform cannot identify a peer.
// Every other error wraps errPeerIdentity.
func readPeerCred(conn net.Conn) (peerCred, error) {
	sc, ok := conn.(syscall.Conn)
	if !ok {
		return peerCred{}, fmt.Errorf("%w: connection type %T has no file descriptor", errPeerIdentity, conn)
	}
	raw, err := sc.SyscallConn()
	if err != nil {
		return peerCred{}, fmt.Errorf("%w: cannot get the socket: %w", errPeerIdentity, err)
	}

	var (
		cred    peerCred
		credErr error
	)
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = peerCredFromFD(fd)
	}); err != nil {
		return peerCred{}, fmt.Errorf("%w: cannot get the socket: %w", errPeerIdentity, err)
	}
	if credErr != nil {
		if errors.Is(credErr, errNoPeerCred) {
			return peerCred{}, credErr
		}

		return peerCred{}, fmt.Errorf("%w: cannot read the peer credentials: %w", errPeerIdentity, credErr)
	}

	return cred, nil
}
