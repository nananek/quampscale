//go:build linux

package bearerproxy

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	afVSOCK       = 40
	vmaddrCIDAny  = 0xffffffff
	vmaddrPortAny = 0xffffffff
)

type vsockAddr struct {
	cid  uint32
	port uint32
}

func (a vsockAddr) Network() string { return "vsock" }
func (a vsockAddr) String() string  { return fmt.Sprintf("vsock:%d:%d", a.cid, a.port) }

func encodeSockaddrVM(port, cid uint32) [16]byte {
	var b [16]byte
	binary.NativeEndian.PutUint16(b[0:2], afVSOCK)
	binary.NativeEndian.PutUint32(b[4:8], port)
	binary.NativeEndian.PutUint32(b[8:12], cid)
	return b
}

func decodeSockaddrVMPort(b [16]byte) uint32 {
	return binary.NativeEndian.Uint32(b[4:8])
}

func decodeSockaddrVMCID(b [16]byte) uint32 {
	return binary.NativeEndian.Uint32(b[8:12])
}

type vsockListener struct {
	fd              int
	port            uint32
	expectedGuestID uint32
	mu              sync.Mutex
	closed          bool
}

func listenVSock(expectedGuestCID uint32) (net.Listener, uint32, error) {
	fd, err := syscall.Socket(afVSOCK, syscall.SOCK_STREAM, 0)
	if err != nil {
		return nil, 0, fmt.Errorf("vsock socket を作れない (vhost-vsock が使えるか確認): %w", err)
	}
	syscall.CloseOnExec(fd)
	fail := func(err error) (net.Listener, uint32, error) {
		_ = syscall.Close(fd)
		return nil, 0, err
	}

	sa := encodeSockaddrVM(vmaddrPortAny, vmaddrCIDAny)
	_, _, errno := syscall.Syscall(syscall.SYS_BIND, uintptr(fd), uintptr(unsafe.Pointer(&sa[0])), uintptr(len(sa)))
	if errno != 0 {
		return fail(fmt.Errorf("vsock bind: %w", errno))
	}
	var out [16]byte
	l := uint32(len(out))
	_, _, errno = syscall.Syscall(syscall.SYS_GETSOCKNAME, uintptr(fd), uintptr(unsafe.Pointer(&out[0])), uintptr(unsafe.Pointer(&l)))
	if errno != 0 {
		return fail(fmt.Errorf("vsock getsockname: %w", errno))
	}
	if l < 16 {
		return fail(errors.New("vsock getsockname の長さが不正"))
	}
	port := decodeSockaddrVMPort(out)
	if err := syscall.Listen(fd, 128); err != nil {
		return fail(fmt.Errorf("vsock listen: %w", err))
	}
	if err := syscall.SetNonblock(fd, true); err != nil {
		return fail(fmt.Errorf("vsock listener setnonblock: %w", err))
	}
	return &vsockListener{fd: fd, port: port, expectedGuestID: expectedGuestCID}, port, nil
}

type pollFD struct {
	fd      int32
	events  int16
	revents int16
}

func (l *vsockListener) isClosed() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.closed
}

func (l *vsockListener) waitReadable() {
	p := pollFD{fd: int32(l.fd), events: 0x001} // POLLIN
	_, _, _ = syscall.Syscall(syscall.SYS_POLL, uintptr(unsafe.Pointer(&p)), 1, 100)
}

func (l *vsockListener) Accept() (net.Conn, error) {
	for {
		if l.isClosed() {
			return nil, net.ErrClosed
		}
		// syscall.Accept は返った sockaddr_vm を Go の Sockaddr に変換できず
		// EAFNOSUPPORT になるため、accept4 を直接呼んで fd だけ受け取る。
		nfd, _, errno := syscall.Syscall6(syscall.SYS_ACCEPT4, uintptr(l.fd), 0, 0, uintptr(syscall.SOCK_CLOEXEC|syscall.SOCK_NONBLOCK), 0, 0)
		if errno == 0 {
			peer, err := getPeerVM(int(nfd))
			if err != nil {
				_ = syscall.Close(int(nfd))
				return nil, fmt.Errorf("vsock getpeername: %w", err)
			}
			if l.expectedGuestID != 0 && peer.cid != l.expectedGuestID {
				_ = syscall.Close(int(nfd))
				continue
			}
			f := os.NewFile(nfd, "vsock-conn")
			if f == nil {
				_ = syscall.Close(int(nfd))
				return nil, errors.New("vsock accept: file を作れない")
			}
			return &vsockConn{f: f, local: vsockAddr{cid: vmaddrCIDAny, port: l.port}, remote: peer}, nil
		}
		if errno == syscall.EINTR {
			continue
		}
		if errno == syscall.EAGAIN || errno == syscall.EWOULDBLOCK {
			l.waitReadable()
			continue
		}
		if l.isClosed() {
			return nil, net.ErrClosed
		}
		return nil, errno
	}
}

func (l *vsockListener) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil
	}
	l.closed = true
	return syscall.Close(l.fd)
}

func (l *vsockListener) Addr() net.Addr {
	return vsockAddr{cid: vmaddrCIDAny, port: l.port}
}

func getPeerVM(fd int) (vsockAddr, error) {
	var out [16]byte
	l := uint32(len(out))
	_, _, errno := syscall.Syscall(syscall.SYS_GETPEERNAME, uintptr(fd), uintptr(unsafe.Pointer(&out[0])), uintptr(unsafe.Pointer(&l)))
	if errno != 0 {
		return vsockAddr{}, errno
	}
	if l < 16 {
		return vsockAddr{}, errors.New("短い sockaddr_vm")
	}
	return vsockAddr{cid: decodeSockaddrVMCID(out), port: decodeSockaddrVMPort(out)}, nil
}

type vsockConn struct {
	f      *os.File
	local  vsockAddr
	remote vsockAddr
}

func (c *vsockConn) Read(p []byte) (int, error)  { return c.f.Read(p) }
func (c *vsockConn) Write(p []byte) (int, error) { return c.f.Write(p) }
func (c *vsockConn) Close() error                { return c.f.Close() }
func (c *vsockConn) LocalAddr() net.Addr         { return c.local }
func (c *vsockConn) RemoteAddr() net.Addr        { return c.remote }
func (c *vsockConn) SetDeadline(t time.Time) error {
	return c.f.SetDeadline(t)
}
func (c *vsockConn) SetReadDeadline(t time.Time) error {
	return c.f.SetReadDeadline(t)
}
func (c *vsockConn) SetWriteDeadline(t time.Time) error {
	return c.f.SetWriteDeadline(t)
}
