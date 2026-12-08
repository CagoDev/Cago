package platform

import (
	"encoding/binary"
	"net/netip"
	"testing"
)

// tcpRow builds one MIB_TCPROW_OWNER_PID as the system lays it out:
// little-endian DWORDs; addresses in network byte order; ports in network
// byte order in the low 16 bits of their DWORD.
func tcpRow(local, remote netip.AddrPort, pid uint32) []byte {
	row := make([]byte, 24)
	binary.LittleEndian.PutUint32(row[0:], 5) // MIB_TCP_STATE_ESTAB
	local4, remote4 := local.Addr().As4(), remote.Addr().As4()
	copy(row[4:], local4[:])
	binary.BigEndian.PutUint16(row[8:], local.Port())
	copy(row[12:], remote4[:])
	binary.BigEndian.PutUint16(row[16:], remote.Port())
	binary.LittleEndian.PutUint32(row[20:], pid)
	return row
}

func tcpTable(rows ...[]byte) []byte {
	table := binary.LittleEndian.AppendUint32(nil, uint32(len(rows)))
	for _, r := range rows {
		table = append(table, r...)
	}
	return table
}

func TestFindTCPOwner(t *testing.T) {
	t.Parallel()

	server := netip.MustParseAddrPort("127.0.0.1:50000")
	client := netip.MustParseAddrPort("127.0.0.1:4660")   // port 0x1234
	swapped := netip.MustParseAddrPort("127.0.0.1:13330") // port 0x3412
	other := netip.MustParseAddrPort("127.0.0.1:50001")
	table := tcpTable(
		// Matches only if ports are read in the wrong byte order.
		tcpRow(swapped, server, 400),
		// The server's own end of the connection: the mirror image.
		tcpRow(server, client, 100),
		// Another connection from the same client port to another server.
		tcpRow(client, other, 300),
		// The client's end.
		tcpRow(client, server, 200),
	)

	pid, err := findTCPOwner(table, client, server)
	if err != nil {
		t.Fatalf("findTCPOwner: %v", err)
	}
	if pid != 200 {
		t.Errorf("pid = %d, want 200", pid)
	}
}

func TestFindTCPOwnerNotFound(t *testing.T) {
	t.Parallel()

	a := netip.MustParseAddrPort("127.0.0.1:1000")
	b := netip.MustParseAddrPort("127.0.0.1:2000")
	if _, err := findTCPOwner(tcpTable(tcpRow(b, a, 1)), a, b); err == nil {
		t.Error("findTCPOwner found a row that does not exist")
	}
	if _, err := findTCPOwner(tcpTable(), a, b); err == nil {
		t.Error("findTCPOwner found a row in an empty table")
	}
}

func TestFindTCPOwnerRejectsTruncatedTable(t *testing.T) {
	t.Parallel()

	a := netip.MustParseAddrPort("127.0.0.1:1000")
	b := netip.MustParseAddrPort("127.0.0.1:2000")
	table := tcpTable(tcpRow(a, b, 1))
	for _, n := range []int{0, 3, len(table) - 1} {
		if _, err := findTCPOwner(table[:n], a, b); err == nil {
			t.Errorf("findTCPOwner accepted a table cut to %d bytes", n)
		}
	}
}
