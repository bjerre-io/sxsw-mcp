package sound

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"slices"
	"time"
)

type peerKey struct{}

// Peer is who connected to the socket, from SO_PEERCRED.
type Peer struct {
	UID, GID uint32
	PID      int32
	OK       bool
}

// Socket serves the sound routes on a Unix socket, without a token. Access control:
// the socket file is mode 0660 (owner and group; the fleet picks the group), and, when
// uids is not empty, the peer's uid (SO_PEERCRED) must be one of them (403 otherwise).
type Socket struct {
	Path string
	srv  *http.Server
	ln   net.Listener
}

// ListenSocket removes a stale socket at path, listens, sets mode 0660 and, when
// gid >= 0, the group, and serves h in the background until Close.
func ListenSocket(path string, uids []uint32, gid int, h http.Handler, log *slog.Logger) (*Socket, error) {
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("SOUND_SOCKET %s exists and is not a socket", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o660); err != nil {
		ln.Close()
		return nil, err
	}
	if gid >= 0 {
		if err := os.Chown(path, -1, gid); err != nil {
			ln.Close()
			return nil, err
		}
	}
	srv := &http.Server{
		Handler:           PeerCheck(uids, h),
		ReadHeaderTimeout: 10 * time.Second,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			return context.WithValue(ctx, peerKey{}, peerOf(c))
		},
	}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) && log != nil {
			log.Error("sound socket", "err", err)
		}
	}()
	return &Socket{Path: path, srv: srv, ln: ln}, nil
}

// Close stops the listener (which removes the socket file) and waits for requests.
func (s *Socket) Close(ctx context.Context) error {
	err := s.srv.Shutdown(ctx)
	os.Remove(s.Path)
	return err
}

// PeerCheck refuses (403) a peer whose uid isn't in uids; empty uids lets every peer
// through (the file's permissions decide).
func PeerCheck(uids []uint32, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(uids) > 0 {
			p, _ := r.Context().Value(peerKey{}).(Peer)
			if !p.OK || !slices.Contains(uids, p.UID) {
				writeErr(w, http.StatusForbidden, "forbidden", "this user may not use the sound socket")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
