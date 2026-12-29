//go:build !linux

package control

import "net"

// checkPeer relies on socket file permissions on non-Linux systems.
func checkPeer(net.Conn) error { return nil }

// checkDir can't check the owner on non-Linux systems.
func checkDir(string) error { return nil }
