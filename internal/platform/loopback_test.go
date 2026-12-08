package platform_test

import (
	"net"
	"net/netip"
	"testing"

	"github.com/CagoDev/cago/internal/platform"
)

// addrConn is a net.Conn that only reports addresses.
type addrConn struct {
	net.Conn
	local, remote net.Addr
}

func (c addrConn) LocalAddr() net.Addr  { return c.local }
func (c addrConn) RemoteAddr() net.Addr { return c.remote }

func TestLoopbackPeerPIDRejectsOtherConnections(t *testing.T) {
	t.Parallel()

	pipeA, pipeB := net.Pipe()
	defer pipeA.Close()
	defer pipeB.Close()

	tcp := func(s string) net.Addr { return net.TCPAddrFromAddrPort(netip.MustParseAddrPort(s)) }
	tests := map[string]net.Conn{
		"in-memory pipe": pipeA,
		"remote peer":    addrConn{local: tcp("10.0.0.1:50000"), remote: tcp("10.0.0.2:40000")},
		"remote local":   addrConn{local: tcp("10.0.0.1:50000"), remote: tcp("127.0.0.1:40000")},
		"IPv6 loopback":  addrConn{local: tcp("[::1]:50000"), remote: tcp("[::1]:40000")},
	}
	for name, conn := range tests {
		if pid, err := platform.LoopbackPeerPID(conn); err == nil {
			t.Errorf("%s: LoopbackPeerPID = %d, want error", name, pid)
		}
	}
}
