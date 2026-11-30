package plugin

import (
	"context"
	"fmt"
	"net"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCheckPeer(t *testing.T) {
	t.Parallel()

	const (
		wantUID   = 501
		pluginPID = 4000
	)

	tests := []struct {
		name    string
		peer    peerCred
		wantUID int
		wantErr string
	}{
		{
			name:    "same UID",
			peer:    peerCred{uid: wantUID, pid: pluginPID},
			wantUID: wantUID,
		},
		{
			name:    "different UID",
			peer:    peerCred{uid: wantUID + 1, pid: pluginPID},
			wantUID: wantUID,
			wantErr: "the peer UID is not 501",
		},
		{
			name:    "effective UID not available",
			peer:    peerCred{uid: wantUID, pid: pluginPID},
			wantUID: -1,
			wantErr: "the peer UID is not -1",
		},
		{
			name:    "PID the platform could not report",
			peer:    peerCred{uid: wantUID, pid: 0},
			wantUID: wantUID,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := checkPeer(tc.peer, tc.wantUID)

			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, errPeerIdentity)
			require.ErrorContains(t, err, tc.wantErr)
			require.ErrorContains(t, err, fmt.Sprintf("peer UID %d, PID %d", tc.peer.uid, tc.peer.pid),
				"the error must name the peer UID and PID")
		})
	}
}

func TestReadPeerCred_RefusesConnWithoutFileDescriptor(t *testing.T) {
	t.Parallel()

	client, server := net.Pipe()
	t.Cleanup(func() {
		_ = client.Close()
		_ = server.Close()
	})

	cred, err := readPeerCred(client)
	require.ErrorIs(t, err, errPeerIdentity)
	require.Zero(t, cred)
}

func TestManager_waitForSocket_ReturnsAtOnceOnIdentityError(t *testing.T) {
	t.Parallel()

	m := newTestManager(t, "")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)

	var dials int
	dial := func(context.Context) (net.Conn, error) {
		dials++
		return nil, fmt.Errorf("%w: peer UID 1, PID 2", errPeerIdentity)
	}

	start := time.Now()
	err := m.waitForSocket(ctx, dial)
	require.ErrorIs(t, err, errPeerIdentity)
	require.Less(t, time.Since(start), time.Second, "an identity error must stop the wait at once")
	require.Equal(t, 1, dials, "an identity error must not cause a retry")
}

func TestManager_waitForSocket_RetriesOtherDialErrors(t *testing.T) {
	t.Parallel()

	m := newTestManager(t, "")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)

	dialErrs := []error{syscall.ENOENT, syscall.ECONNREFUSED}
	var dials int
	dial := func(context.Context) (net.Conn, error) {
		dials++
		if dials <= len(dialErrs) {
			return nil, &net.OpError{Op: "dial", Net: networkUnix, Err: dialErrs[dials-1]}
		}
		client, server := net.Pipe()
		_ = server.Close()
		return client, nil
	}

	require.NoError(t, m.waitForSocket(ctx, dial))
	require.Equal(t, len(dialErrs)+1, dials, "other dial errors must cause a retry")
}

func TestManager_waitForSocket_StopsWhenContextEnds(t *testing.T) {
	t.Parallel()

	m := newTestManager(t, "")
	ctx, cancel := context.WithTimeout(context.Background(), 3*socketPollInterval)
	t.Cleanup(cancel)

	dial := func(context.Context) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Net: networkUnix, Err: syscall.ENOENT}
	}

	require.ErrorIs(t, m.waitForSocket(ctx, dial), context.DeadlineExceeded)
}
