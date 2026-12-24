//go:build linux

package mcp

import (
	"fmt"
	"net"
	"syscall"
)

func peerUID(conn *net.UnixConn) (uint32, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, err
	}
	var uid uint32
	var opErr error
	if err := raw.Control(func(fd uintptr) {
		cred, err := syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
		if err != nil {
			opErr = err
			return
		}
		uid = cred.Uid
	}); err != nil {
		return 0, err
	}
	if opErr != nil {
		return 0, opErr
	}
	return uid, nil
}

func checkPeerUID(conn net.Conn, allowed map[uint32]struct{}) (uint32, error) {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return 0, fmt.Errorf("connection is not a unix socket")
	}
	uid, err := peerUID(uc)
	if err != nil {
		return 0, err
	}
	if _, ok := allowed[uid]; !ok {
		return uid, fmt.Errorf("peer uid %d is not allowed", uid)
	}
	return uid, nil
}
