//go:build !linux

package control

import "net"

// checkPeer relies on socket file permissions on non-Linux systems.
func checkPeer(net.Conn) error { return nil }
