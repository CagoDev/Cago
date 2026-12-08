package netstack

import (
	"context"
	"encoding/binary"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/CagoDev/cago/internal/vm"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/header"
)

// testTimeout bounds every wait so that a broken network fails the test
// instead of hanging it. It is never reached when the network works.
const testTimeout = 5 * time.Second

// decision is a forwarding decision that the network reported to its hooks.
type decision struct {
	proto     tcpip.TransportProtocolNumber
	dst       tcpip.Address
	forwarded bool // passed the destination filter; false: dropped by it
}

// newHookedNetwork returns a network whose forwarding decisions are sent to
// the returned channel and which never forwards anything to the host, and
// the hypervisor's end of its connection.
func newHookedNetwork(t *testing.T) (vm net.Conn, decisions <-chan decision) {
	t.Helper()
	n, err := New(Options{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ch := make(chan decision, 64)
	n.hooks.dropped = func(proto tcpip.TransportProtocolNumber, dst tcpip.Address) {
		ch <- decision{proto: proto, dst: dst}
	}
	n.hooks.forwarding = func(proto tcpip.TransportProtocolNumber, dst tcpip.Address) bool {
		ch <- decision{proto: proto, dst: dst, forwarded: true}
		return false
	}
	hypervisor, vm := net.Pipe()
	served := make(chan error, 1)
	go func() { served <- n.ServeQEMU(context.Background(), hypervisor) }()
	t.Cleanup(func() {
		_ = vm.Close()
		<-served
		_ = n.Close()
	})
	return vm, ch
}

func addr(s string) tcpip.Address { return tcpip.AddrFrom4(netip.MustParseAddr(s).As4()) }

func mac(s string) tcpip.LinkAddress {
	m, err := net.ParseMAC(s)
	if err != nil {
		panic(err)
	}
	return tcpip.LinkAddress(m)
}

// guestFrame builds an Ethernet frame from the guest to the gateway carrying
// an IPv4 packet from the guest address to dst: a UDP datagram without
// payload, or a TCP SYN.
func guestFrame(proto tcpip.TransportProtocolNumber, dst tcpip.Address, port uint16) []byte {
	src := addr(guestIP)
	transportLen := header.UDPMinimumSize
	if proto == header.TCPProtocolNumber {
		transportLen = header.TCPMinimumSize
	}
	b := make([]byte, header.EthernetMinimumSize+header.IPv4MinimumSize+transportLen)
	header.Ethernet(b).Encode(&header.EthernetFields{
		SrcAddr: mac(vm.GuestMAC().String()),
		DstAddr: mac(gatewayMAC),
		Type:    header.IPv4ProtocolNumber,
	})
	ip := header.IPv4(b[header.EthernetMinimumSize:])
	ip.Encode(&header.IPv4Fields{
		TotalLength: uint16(header.IPv4MinimumSize + transportLen),
		TTL:         64,
		Protocol:    uint8(proto),
		SrcAddr:     src,
		DstAddr:     dst,
	})
	ip.SetChecksum(^ip.CalculateChecksum())
	payload := ip[header.IPv4MinimumSize:]
	if proto == header.TCPProtocolNumber {
		tcp := header.TCP(payload)
		tcp.Encode(&header.TCPFields{
			SrcPort:    40000,
			DstPort:    port,
			SeqNum:     1,
			DataOffset: header.TCPMinimumSize,
			Flags:      header.TCPFlagSyn,
			WindowSize: 65535,
		})
		xsum := header.PseudoHeaderChecksum(header.TCPProtocolNumber, src, dst, uint16(transportLen))
		tcp.SetChecksum(^tcp.CalculateChecksum(xsum))
	} else {
		header.UDP(payload).Encode(&header.UDPFields{SrcPort: 40000, DstPort: port, Length: uint16(transportLen)})
	}
	return b
}

// send writes frame in the framing of QEMU's -netdev stream backend.
func send(t *testing.T, vm net.Conn, frame []byte) {
	t.Helper()
	msg := binary.BigEndian.AppendUint32(nil, uint32(len(frame)))
	_ = vm.SetWriteDeadline(time.Now().Add(testTimeout))
	if _, err := vm.Write(append(msg, frame...)); err != nil {
		t.Fatalf("send frame: %v", err)
	}
}

func TestGuestTrafficToHostOrSubnetIsNotForwarded(t *testing.T) {
	t.Parallel()
	// A packet to a forwardable address. The switch handles frames one after
	// the other, so once its decision arrives, the frame sent before it has
	// been handled completely.
	sentinel := addr("192.0.2.1")
	tests := []struct {
		name  string
		proto tcpip.TransportProtocolNumber
		dst   string
		// reachesFilter tells whether gVisor hands the packet to the
		// forwarders at all. It drops packets to loopback addresses
		// itself, and TCP segments to 0.0.0.0.
		reachesFilter bool
	}{
		{"UDP to 0.0.0.0", header.UDPProtocolNumber, "0.0.0.0", true},
		{"UDP to 127.0.0.1", header.UDPProtocolNumber, "127.0.0.1", false},
		{"UDP to subnet address", header.UDPProtocolNumber, "192.168.127.5", true},
		{"UDP to gateway port without listener", header.UDPProtocolNumber, "192.168.127.1", true},
		{"TCP to 0.0.0.0", header.TCPProtocolNumber, "0.0.0.0", false},
		{"TCP to 127.0.0.1", header.TCPProtocolNumber, "127.0.0.1", false},
		{"TCP to subnet address", header.TCPProtocolNumber, "192.168.127.5", true},
		{"TCP to gateway port without listener", header.TCPProtocolNumber, "192.168.127.1", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			vm, decisions := newHookedNetwork(t)
			dst := addr(tt.dst)
			send(t, vm, guestFrame(tt.proto, dst, 8080))
			send(t, vm, guestFrame(header.UDPProtocolNumber, sentinel, 8080))

			dropped := false
			timeout := time.After(testTimeout)
			for {
				var d decision
				select {
				case d = <-decisions:
				case <-timeout:
					t.Fatal("the sentinel packet did not reach the forwarders")
				}
				if d.dst == sentinel {
					break
				}
				if d.forwarded {
					t.Fatalf("packet to %v passed the destination filter", d.dst)
				}
				if d.dst == dst && d.proto == tt.proto {
					dropped = true
				}
			}
			if dropped != tt.reachesFilter {
				t.Errorf("dropped by the destination filter: %v, want %v", dropped, tt.reachesFilter)
			}
		})
	}
}

func TestCloseWhileGuestSendsFrames(t *testing.T) {
	t.Parallel()
	// The guest floods the gateway with frames that the network drops.
	frame := guestFrame(header.UDPProtocolNumber, addr("192.168.127.5"), 8080)
	msg := append(binary.BigEndian.AppendUint32(nil, uint32(len(frame))), frame...)
	for range 20 {
		n, err := New(Options{})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		hypervisor, vm := net.Pipe()
		served := make(chan error, 1)
		go func() { served <- n.ServeQEMU(context.Background(), hypervisor) }()
		flooding := make(chan struct{})
		flooded := make(chan struct{})
		go func() {
			defer close(flooded)
			for i := 0; ; i++ {
				if _, err := vm.Write(msg); err != nil {
					return
				}
				if i == 0 {
					close(flooding)
				}
			}
		}()
		<-flooding

		if err := n.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		_ = vm.Close()
		<-flooded
		<-served
	}
}
