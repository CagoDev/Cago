package netstack_test

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/link/ethernet"
	"gvisor.dev/gvisor/pkg/tcpip/network/arp"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
	"gvisor.dev/gvisor/pkg/waiter"

	"github.com/CagoDev/cago/internal/netstack"
)

// Addresses from the network specification: subnet 192.168.127.0/24 with the
// gateway at .1 and the guest at .2.
var (
	gatewayAddr = tcpip.AddrFrom4([4]byte{192, 168, 127, 1})
	guestAddr   = tcpip.AddrFrom4([4]byte{192, 168, 127, 2})
)

const guestNIC tcpip.NICID = 1

// guest is an in-process stand-in for the virtual machine: a second gVisor
// stack that exchanges Ethernet frames with the network using the framing of
// QEMU's -netdev stream backend (a 4-byte big-endian length, then the frame).
type guest struct {
	stack *stack.Stack
	// stop disconnects the guest and stops its stack. It is idempotent.
	stop func()
}

// startGuest connects a guest stack with the given MAC address to conn. The
// guest has no address until configured with setAddress. Everything is torn
// down when the test ends.
func startGuest(t *testing.T, conn net.Conn, mac net.HardwareAddr) *guest {
	t.Helper()
	link := channel.New(256, 1500, tcpip.LinkAddress(mac))
	s := stack.New(stack.Options{
		NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocol, arp.NewProtocol},
		TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol},
	})
	if err := s.CreateNIC(guestNIC, ethernet.New(link)); err != nil {
		t.Fatalf("CreateNIC: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { // guest -> network
		defer wg.Done()
		for {
			pkt := link.ReadContext(ctx)
			if pkt == nil {
				return
			}
			frame := pkt.ToView().AsSlice()
			msg := binary.BigEndian.AppendUint32(make([]byte, 0, 4+len(frame)), uint32(len(frame)))
			msg = append(msg, frame...)
			pkt.DecRef()
			if _, err := conn.Write(msg); err != nil {
				return
			}
		}
	}()
	go func() { // network -> guest
		defer wg.Done()
		var size [4]byte
		for {
			if _, err := io.ReadFull(conn, size[:]); err != nil {
				return
			}
			frame := make([]byte, binary.BigEndian.Uint32(size[:]))
			if _, err := io.ReadFull(conn, frame); err != nil {
				return
			}
			pkt := stack.NewPacketBuffer(stack.PacketBufferOptions{Payload: buffer.MakeWithData(frame)})
			link.InjectInbound(0, pkt)
			pkt.DecRef()
		}
	}()
	stop := sync.OnceFunc(func() {
		cancel()
		_ = conn.Close()
		wg.Wait()
		s.Destroy()
		link.Close()
	})
	t.Cleanup(stop)
	return &guest{stack: s, stop: stop}
}

// setAddress gives the guest a static address in the /24 subnet and a
// default route through the gateway.
func (g *guest) setAddress(t *testing.T, addr tcpip.Address) {
	t.Helper()
	if err := g.stack.AddProtocolAddress(guestNIC, tcpip.ProtocolAddress{
		Protocol:          ipv4.ProtocolNumber,
		AddressWithPrefix: tcpip.AddressWithPrefix{Address: addr, PrefixLen: 24},
	}, stack.AddressProperties{}); err != nil {
		t.Fatalf("AddProtocolAddress: %v", err)
	}
	subnet := tcpip.AddressWithPrefix{Address: addr, PrefixLen: 24}.Subnet()
	g.stack.SetRouteTable([]tcpip.Route{
		{Destination: subnet, NIC: guestNIC},
		{Destination: tcpip.AddressWithPrefix{PrefixLen: 0}.Subnet(), Gateway: gatewayAddr, NIC: guestNIC},
	})
}

// newNetwork creates a network, connects a guest to it over an in-memory
// pipe and returns both. The network is closed when the test ends.
func newNetwork(t *testing.T) (*netstack.Network, *guest) {
	t.Helper()
	n, err := netstack.New(netstack.Options{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = n.Close() })

	hypervisor, vm := net.Pipe()
	served := make(chan error, 1)
	go func() { served <- n.ServeQEMU(context.Background(), hypervisor) }()
	t.Cleanup(func() {
		_ = vm.Close()
		<-served
	})
	return n, startGuest(t, vm, n.GuestMAC())
}

// DNS response codes (RFC 1035 §4.1.1).
const (
	rcodeSuccess  = 0
	rcodeNXDomain = 3
)

// lookupA sends a DNS query for the A record of name to the gateway over UDP
// and returns the response code and the first address in the answer.
func (g *guest) lookupA(t *testing.T, name string) (rcode int, addr net.IP) {
	t.Helper()
	conn, err := gonet.DialUDP(g.stack, nil, &tcpip.FullAddress{NIC: guestNIC, Addr: gatewayAddr, Port: 53}, ipv4.ProtocolNumber)
	if err != nil {
		t.Fatalf("guest DialUDP: %v", err)
	}
	defer conn.Close()

	// Header: ID 0x1234, flags RD, one question.
	query := []byte{0x12, 0x34, 0x01, 0x00, 0, 1, 0, 0, 0, 0, 0, 0}
	query = appendName(query, name)
	query = append(query, 0, 1, 0, 1) // type A, class IN
	if _, err := conn.Write(query); err != nil {
		t.Fatalf("send DNS query: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(testTimeout))
	buf := make([]byte, 512)
	n, err := conn.Read(buf)
	if err != nil {
		t.Fatalf("read DNS response: %v", err)
	}
	resp := buf[:n]
	if len(resp) < 12 || resp[0] != 0x12 || resp[1] != 0x34 {
		t.Fatalf("malformed DNS response % x", resp)
	}
	rcode = int(resp[3] & 0x0f)
	answers := int(binary.BigEndian.Uint16(resp[6:8]))
	off := skipName(t, resp, 12) + 4 // question name, type, class
	for range answers {
		off = skipName(t, resp, off)
		if off+10 > len(resp) {
			t.Fatalf("truncated DNS answer % x", resp)
		}
		typ := binary.BigEndian.Uint16(resp[off:])
		length := int(binary.BigEndian.Uint16(resp[off+8:]))
		off += 10
		if off+length > len(resp) {
			t.Fatalf("truncated DNS answer % x", resp)
		}
		if typ == 1 && length == 4 {
			return rcode, net.IP(resp[off : off+4])
		}
		off += length
	}
	return rcode, nil
}

func appendName(b []byte, name string) []byte {
	for label := range strings.SplitSeq(strings.TrimSuffix(name, "."), ".") {
		b = append(b, byte(len(label)))
		b = append(b, label...)
	}
	return append(b, 0)
}

// skipName returns the offset just after the domain name at off.
func skipName(t *testing.T, msg []byte, off int) int {
	t.Helper()
	for off < len(msg) {
		switch l := int(msg[off]); {
		case l == 0:
			return off + 1
		case l&0xc0 == 0xc0: // compression pointer
			return off + 2
		default:
			off += 1 + l
		}
	}
	t.Fatalf("truncated DNS name in % x", msg)
	return 0
}

// dhcpOffer is the part of a DHCP offer (RFC 2131, RFC 2132) the tests check.
type dhcpOffer struct {
	yourAddr  net.IP
	router    net.IP
	dnsServer net.IP
}

// discover broadcasts a DHCPDISCOVER from the guest, which has no address
// yet, and returns the offer it receives.
func (g *guest) discover(t *testing.T, mac net.HardwareAddr) dhcpOffer {
	t.Helper()
	// A client without an address sends from 0.0.0.0.
	if err := g.stack.AddProtocolAddress(guestNIC, tcpip.ProtocolAddress{
		Protocol:          ipv4.ProtocolNumber,
		AddressWithPrefix: tcpip.AddressWithPrefix{Address: header.IPv4Any},
	}, stack.AddressProperties{}); err != nil {
		t.Fatalf("AddProtocolAddress(0.0.0.0): %v", err)
	}
	var wq waiter.Queue
	ep, tcpipErr := g.stack.NewEndpoint(udp.ProtocolNumber, ipv4.ProtocolNumber, &wq)
	if tcpipErr != nil {
		t.Fatalf("NewEndpoint: %v", tcpipErr)
	}
	ep.SocketOptions().SetBroadcast(true)
	if err := ep.Bind(tcpip.FullAddress{NIC: guestNIC, Port: 68}); err != nil {
		ep.Close()
		t.Fatalf("Bind: %v", err)
	}
	conn := gonet.NewUDPConn(&wq, ep)
	defer conn.Close()

	xid := []byte{0xca, 0x90, 0x00, 0x01}
	msg := make([]byte, 236)
	msg[0], msg[1], msg[2] = 1, 1, 6 // BOOTREQUEST, Ethernet, 6-byte address
	copy(msg[4:8], xid)
	msg[10] = 0x80 // broadcast flag
	copy(msg[28:], mac)
	msg = append(msg, 99, 130, 83, 99) // magic cookie
	msg = append(msg, 53, 1, 1, 255)   // DHCPDISCOVER, end
	if _, err := conn.WriteTo(msg, &net.UDPAddr{IP: net.IPv4bcast, Port: 67}); err != nil {
		t.Fatalf("send DHCPDISCOVER: %v", err)
	}

	_ = conn.SetReadDeadline(time.Now().Add(testTimeout))
	buf := make([]byte, 1500)
	for {
		n, _, err := conn.ReadFrom(buf)
		if err != nil {
			t.Fatalf("read DHCP offer: %v", err)
		}
		reply := buf[:n]
		if len(reply) < 240 || reply[0] != 2 || string(reply[4:8]) != string(xid) {
			continue // not a reply to this request
		}
		offer := dhcpOffer{yourAddr: net.IP(slices.Clone(reply[16:20]))}
		for opts := reply[240:]; len(opts) >= 2 && opts[0] != 255; {
			code, length := opts[0], int(opts[1])
			if code == 0 { // pad
				opts = opts[1:]
				continue
			}
			if len(opts) < 2+length {
				t.Fatalf("truncated DHCP option %d", code)
			}
			value := opts[2 : 2+length]
			switch {
			case code == 3 && length >= 4:
				offer.router = net.IP(slices.Clone(value[:4]))
			case code == 6 && length >= 4:
				offer.dnsServer = net.IP(slices.Clone(value[:4]))
			}
			opts = opts[2+length:]
		}
		return offer
	}
}

// failFastARP makes the guest give up resolving an unanswered address after
// a few milliseconds instead of seconds.
func (g *guest) failFastARP(t *testing.T) {
	t.Helper()
	c := stack.DefaultNUDConfigurations()
	c.RetransmitTimer = 10 * time.Millisecond
	c.LearnRetransmitTimer = false
	c.MaxMulticastProbes = 2
	if err := g.stack.SetNUDConfigurations(guestNIC, ipv4.ProtocolNumber, c); err != nil {
		t.Fatalf("SetNUDConfigurations: %v", err)
	}
}

// dial connects from the guest to a TCP address in the network.
func (g *guest) dial(ctx context.Context, addr tcpip.Address, port uint16) (net.Conn, error) {
	return gonet.DialContextTCP(ctx, g.stack, tcpip.FullAddress{NIC: guestNIC, Addr: addr, Port: port}, ipv4.ProtocolNumber)
}
