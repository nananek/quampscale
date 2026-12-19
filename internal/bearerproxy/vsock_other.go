//go:build !linux

package bearerproxy

import (
	"errors"
	"net"
)

func listenVSock(expectedGuestCID uint32) (net.Listener, uint32, error) {
	return nil, 0, errors.New("vsock は Linux でだけ使える")
}
