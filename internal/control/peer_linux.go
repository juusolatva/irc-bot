//go:build linux

package control

import (
	"fmt"
	"net"
	"os"
	"syscall"
)

// checkDir rejects a socket directory that other users can change, such as
// one they created in advance at the predictable fallback path under /tmp.
// Symbolic links are rejected as well: their owner could redirect them.
func checkDir(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	problem := ""
	st, ok := fi.Sys().(*syscall.Stat_t)
	switch {
	case !fi.IsDir():
		problem = "is not a directory"
	case !ok:
		problem = "has an unknown owner"
	case int(st.Uid) != os.Geteuid():
		problem = "belongs to another user"
	case fi.Mode().Perm()&0o022 != 0:
		problem = "is writable by other users"
	default:
		return nil
	}
	return fmt.Errorf("control socket directory %s %s; fix it or set control.socket to a path in a private directory", dir, problem)
}

// checkPeer rejects a peer running as another user. For the server the
// socket permissions already prevent this; this is defence in depth. The
// client uses it to make sure that the socket belongs to its own user.
func checkPeer(conn net.Conn) error {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return fmt.Errorf("not a unix socket connection")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return err
	}
	var cred *syscall.Ucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return err
	}
	if credErr != nil {
		return credErr
	}
	if int(cred.Uid) != os.Getuid() {
		return fmt.Errorf("peer uid %d is not ours", cred.Uid)
	}
	return nil
}
