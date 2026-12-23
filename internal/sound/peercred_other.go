//go:build !linux

package sound

import "net"

// peerOf: no SO_PEERCRED here, so a socket with SOUND_SOCKET_UIDS refuses everyone.
func peerOf(net.Conn) Peer { return Peer{} }
