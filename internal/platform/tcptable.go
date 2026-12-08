package platform

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
)

// tcpRowSize is the size of MIB_TCPROW_OWNER_PID: six DWORDs.
const tcpRowSize = 24

// findTCPOwner looks up the socket whose local end is local and whose remote
// end is remote in table, a MIB_TCPTABLE_OWNER_PID as returned by
// GetExtendedTcpTable, and returns the PID of the process that owns it.
//
// In the table, addresses are in network byte order, and ports are in
// network byte order in the low 16 bits of their DWORD.
func findTCPOwner(table []byte, local, remote netip.AddrPort) (int, error) {
	if len(table) < 4 {
		return 0, errors.New("TCP table too short")
	}
	n := int(binary.LittleEndian.Uint32(table))
	rows := table[4:]
	if len(rows)/tcpRowSize < n {
		return 0, fmt.Errorf("TCP table has %d bytes for %d rows", len(table), n)
	}
	for i := range n {
		row := rows[i*tcpRowSize : (i+1)*tcpRowSize]
		if endpoint(row[4:]) == local && endpoint(row[12:]) == remote {
			return int(binary.LittleEndian.Uint32(row[20:])), nil
		}
	}
	return 0, fmt.Errorf("no TCP connection from %s to %s", local, remote)
}

// endpoint decodes an address DWORD followed by a port DWORD.
func endpoint(b []byte) netip.AddrPort {
	return netip.AddrPortFrom(netip.AddrFrom4([4]byte(b[0:4])), binary.BigEndian.Uint16(b[4:6]))
}
