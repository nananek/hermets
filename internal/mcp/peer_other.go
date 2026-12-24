//go:build !linux

package mcp

import (
	"errors"
	"net"
)

func checkPeerUID(net.Conn, map[uint32]struct{}) (uint32, error) {
	return 0, errors.New("unix peer credentials are only supported on linux")
}
