package platform

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"unsafe"

	"golang.org/x/sys/windows"
)

// tcpTableOwnerPIDConnections is TCP_TABLE_OWNER_PID_CONNECTIONS from
// iprtrmib.h; golang.org/x/sys/windows does not define it.
const tcpTableOwnerPIDConnections = 4

// LoopbackPeerPID returns the PID of the process that owns the other end
// of conn, a TCP connection between two IPv4 loopback addresses, such as
// one accepted from a listener on 127.0.0.1. It lets a listener check who
// connected before trusting the connection. Other connections are
// rejected with an error.
func LoopbackPeerPID(conn net.Conn) (int, error) {
	local, remote, err := loopbackEnds(conn)
	if err != nil {
		return 0, err
	}
	table, err := tcpConnectionTable()
	if err != nil {
		return 0, fmt.Errorf("peer of %s: %w", local, err)
	}
	// The peer's socket is the mirror image of ours.
	pid, err := findTCPOwner(table, remote, local)
	if err != nil {
		return 0, fmt.Errorf("peer of %s: %w", local, err)
	}
	return pid, nil
}

// loopbackEnds returns the local and remote address of conn if both are
// IPv4 loopback TCP addresses.
func loopbackEnds(conn net.Conn) (local, remote netip.AddrPort, err error) {
	l, lok := conn.LocalAddr().(*net.TCPAddr)
	r, rok := conn.RemoteAddr().(*net.TCPAddr)
	if !lok || !rok {
		return local, remote, fmt.Errorf("peer of %s: not a TCP connection", conn.LocalAddr())
	}
	local, remote = l.AddrPort(), r.AddrPort()
	local = netip.AddrPortFrom(local.Addr().Unmap(), local.Port())
	remote = netip.AddrPortFrom(remote.Addr().Unmap(), remote.Port())
	for _, a := range []netip.Addr{local.Addr(), remote.Addr()} {
		if !a.Is4() || !a.IsLoopback() {
			return local, remote, fmt.Errorf("peer of %s: %s is not an IPv4 loopback address", local, a)
		}
	}
	return local, remote, nil
}

// tcpConnectionTable returns the IPv4 TCP connections with their owning
// processes: a MIB_TCPTABLE_OWNER_PID.
func tcpConnectionTable() ([]byte, error) {
	proc := windows.NewLazySystemDLL("iphlpapi.dll").NewProc("GetExtendedTcpTable")
	if err := proc.Find(); err != nil {
		return nil, err
	}
	size := uint32(4 + 64*tcpRowSize)
	// Connections may be opened between the size query and the read, so
	// retry a few times with the size the system reports.
	for range 5 {
		// []uint32 keeps the buffer aligned for the DWORD fields.
		buf := make([]uint32, (size+3)/4)
		r, _, _ := proc.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)),
			0, windows.AF_INET, tcpTableOwnerPIDConnections, 0)
		switch windows.Errno(r) {
		case windows.ERROR_SUCCESS:
			return unsafe.Slice((*byte)(unsafe.Pointer(&buf[0])), size), nil
		case windows.ERROR_INSUFFICIENT_BUFFER:
			continue
		default:
			return nil, fmt.Errorf("GetExtendedTcpTable: %w", windows.Errno(r))
		}
	}
	return nil, errors.New("GetExtendedTcpTable: the table keeps growing")
}
