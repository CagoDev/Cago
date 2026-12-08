// Package netstack provides the user-mode network of one virtual machine.
//
// The network is built from gvisor-tap-vsock: a virtual switch, a gateway
// running on a gVisor network stack, DHCP and DNS served by the gateway, and
// forwarding of the guest's outbound TCP, UDP and ICMP echo traffic to the
// host's network. The guest is connected through the hypervisor's network
// backend; the host never listens on a port for it.
//
// gvisor-tap-vsock's virtualnetwork package is not used because its Close
// does not stop the network stack or the DHCP and DNS servers.
package netstack

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/CagoDev/cago/internal/vm"
	"github.com/containers/gvisor-tap-vsock/pkg/services/dhcp"
	"github.com/containers/gvisor-tap-vsock/pkg/services/dns"
	"github.com/containers/gvisor-tap-vsock/pkg/services/forwarder"
	"github.com/containers/gvisor-tap-vsock/pkg/tap"
	"github.com/containers/gvisor-tap-vsock/pkg/types"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/network/arp"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/icmp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
)

// The network layout. Every virtual machine has a network of its own, so
// the addresses are the same for all of them.
const (
	subnet     = "192.168.127.0/24"
	gatewayIP  = "192.168.127.1"
	guestIP    = "192.168.127.2"
	gatewayMAC = "5a:94:ef:e4:0c:dd"
	mtu        = 1500
	nicID      = tcpip.NICID(1)
)

// Options configures a network. The zero value is valid.
type Options struct {
	// MonotonicNanos, if not nil, is the monotonic clock of the network
	// stack, in nanoseconds from an arbitrary origin. TCP takes its
	// round-trip samples and transmit times from it, so it should have a
	// resolution far finer than the round trip to the guest. If nil, Go's
	// monotonic clock is used.
	MonotonicNanos func() int64
}

// Network is the virtual network of one virtual machine.
type Network struct {
	stack *stack.Stack
	sw    *tap.Switch

	// closing is cancelled by Close.
	closing context.Context
	close   context.CancelFunc

	mu        sync.Mutex
	connected bool     // ServeQEMU has been given a connection
	closed    bool     // Close has been called
	conn      net.Conn // the connection being served, if any

	// serving counts the running ServeQEMU receive loops. The stack must
	// outlive them: they deliver frames to it.
	serving sync.WaitGroup
	// services counts the goroutines of the DHCP and DNS servers, which
	// return once the stack is destroyed.
	services sync.WaitGroup

	// hooks is set by tests only.
	hooks hooks
}

// hooks lets tests observe the forwarding decisions without the network
// dialing the host. All fields are nil in production.
type hooks struct {
	// dropped is called for each packet that the destination filter drops.
	dropped func(proto tcpip.TransportProtocolNumber, dst tcpip.Address)
	// forwarding is called for each packet that passes the destination
	// filter. The packet is forwarded only if it returns true.
	forwarding func(proto tcpip.TransportProtocolNumber, dst tcpip.Address) bool
}

// New creates the network of one virtual machine. The guest is given the
// address 192.168.127.2 by DHCP when it uses [Network.GuestMAC]; the gateway,
// 192.168.127.1, is its router and DNS server. Close releases the network.
func New(opts Options) (*Network, error) {
	link, err := tap.NewLinkEndpoint(false, mtu, gatewayMAC, gatewayIP, nil)
	if err != nil {
		return nil, fmt.Errorf("netstack: create gateway link: %w", err)
	}
	sw := tap.NewSwitch(false)
	link.Connect(sw)
	sw.Connect(link)

	s, err := newGatewayStack(link, newClock(opts.MonotonicNanos))
	if err != nil {
		return nil, fmt.Errorf("netstack: create gateway stack: %w", err)
	}
	closing, closeFunc := context.WithCancel(context.Background())
	n := &Network{stack: s, sw: sw, closing: closing, close: closeFunc}
	n.forwardOutbound()
	if err := n.startDHCP(); err != nil {
		_ = n.Close()
		return nil, fmt.Errorf("netstack: start DHCP server: %w", err)
	}
	if err := n.startDNS(); err != nil {
		_ = n.Close()
		return nil, fmt.Errorf("netstack: start DNS server: %w", err)
	}
	return n, nil
}

// forwardOutbound forwards the guest's TCP, UDP and ICMP echo traffic to
// addresses outside the network through the host's network.
//
// The address translation table is empty. gvproxy maps an address of the
// subnet to the host's 127.0.0.1 so that the guest can reach services that
// listen only on the host's loopback interface; Cago does not. In addition,
// every packet passes the destination filter of [forwardable] first.
func (n *Network) forwardOutbound() {
	var natLock sync.Mutex
	nat := map[tcpip.Address]tcpip.Address{}
	n.stack.SetTransportProtocolHandler(tcp.ProtocolNumber,
		n.filter(tcp.ProtocolNumber, forwarder.TCP(n.stack, nat, &natLock, false, 0, 0).HandlePacket))
	n.stack.SetTransportProtocolHandler(udp.ProtocolNumber,
		n.filter(udp.ProtocolNumber, forwarder.UDP(n.stack, nat, &natLock, false).HandlePacket))
	n.stack.SetTransportProtocolHandler(icmp.ProtocolNumber4,
		n.filter(icmp.ProtocolNumber4, forwarder.ICMP(n.stack, nat, &natLock).HandlePacket))
}

// packetHandler handles a packet for which the stack has no endpoint. It
// returns true if it took the packet.
type packetHandler func(id stack.TransportEndpointID, pkt *stack.PacketBuffer) bool

// filter passes to next only the packets whose destination is forwardable,
// and drops the others.
func (n *Network) filter(proto tcpip.TransportProtocolNumber, next packetHandler) packetHandler {
	return func(id stack.TransportEndpointID, pkt *stack.PacketBuffer) bool {
		dst := id.LocalAddress
		if !forwardable(dst) {
			if n.hooks.dropped != nil {
				n.hooks.dropped(proto, dst)
			}
			return true
		}
		if n.hooks.forwarding != nil && !n.hooks.forwarding(proto, dst) {
			return true
		}
		return next(id, pkt)
	}
}

// forwardable reports whether the guest's traffic to dst may be forwarded to
// the host's network. The forwarders dial dst from the host, so a dial to an
// unspecified or loopback address would reach the host's own services.
// Addresses that are not unicast and the network's own subnet, which has no
// counterpart outside, are never forwarded either.
func forwardable(dst tcpip.Address) bool {
	if dst.Len() != 4 {
		return false
	}
	addr := netip.AddrFrom4(dst.As4())
	b := addr.As4()
	switch {
	case b[0] == 0: // 0.0.0.0/8, "this network"
		return false
	case b[0] == 127: // 127.0.0.0/8, loopback
		return false
	case b[0] == 169 && b[1] == 254: // 169.254.0.0/16, link-local
		return false
	case b[0] >= 224: // 224.0.0.0/4 multicast, 240.0.0.0/4 reserved and broadcast
		return false
	case netip.MustParsePrefix(subnet).Contains(addr):
		return false
	}
	return true
}

// startDHCP serves DHCP on the gateway. The guest MAC address is always
// given the guest address, and the gateway is the router and DNS server.
func (n *Network) startDHCP() error {
	pool, err := tap.NewIPPool(subnet)
	if err != nil {
		return err
	}
	if err := pool.Reserve(gatewayIP, gatewayMAC); err != nil {
		return err
	}
	if err := pool.Reserve(guestIP, vm.GuestMAC().String()); err != nil {
		return err
	}
	server, err := dhcp.New(&types.Configuration{
		Subnet:    subnet,
		GatewayIP: gatewayIP,
		MTU:       mtu,
	}, n.stack, pool)
	if err != nil {
		return err
	}
	n.services.Go(func() { _ = server.Serve() })
	return nil
}

// startDNS serves DNS on port 53 of the gateway. Names in the cago.internal
// zone are answered locally; other names are resolved by the host.
func (n *Network) startDNS() error {
	gateway := tcpip.FullAddress{NIC: nicID, Addr: addr4(gatewayIP), Port: 53}
	udpConn, err := gonet.DialUDP(n.stack, &gateway, nil, ipv4.ProtocolNumber)
	if err != nil {
		return err
	}
	tcpLn, err := gonet.ListenTCP(n.stack, gateway, ipv4.ProtocolNumber)
	if err != nil {
		_ = udpConn.Close()
		return err
	}
	server, err := dns.New(udpConn, tcpLn, dnsZones())
	if err != nil {
		_ = udpConn.Close()
		_ = tcpLn.Close()
		return err
	}
	n.services.Go(func() { _ = server.Serve() })
	n.services.Go(func() { _ = server.ServeTCP() })
	return nil
}

// dnsZones returns the names the gateway answers itself. There is
// deliberately no name for the host: the guest has no address that leads to
// the host's loopback interface.
func dnsZones() []types.Zone {
	return []types.Zone{{
		Name:      "cago.internal.",
		Protected: true,
		Records: []types.Record{
			{Name: "gateway", IP: net.ParseIP(gatewayIP)},
		},
	}}
}

func newGatewayStack(link stack.LinkEndpoint, clock tcpip.Clock) (*stack.Stack, error) {
	s := stack.New(stack.Options{
		NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocol, arp.NewProtocol},
		TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol, icmp.NewProtocol4},
		Clock:              clock,
	})
	if err := s.CreateNIC(nicID, link); err != nil {
		s.Destroy()
		return nil, errors.New(err.String())
	}
	gateway := addr4(gatewayIP)
	if err := s.AddProtocolAddress(nicID, tcpip.ProtocolAddress{
		Protocol:          ipv4.ProtocolNumber,
		AddressWithPrefix: gateway.WithPrefix(),
	}, stack.AddressProperties{}); err != nil {
		s.Destroy()
		return nil, errors.New(err.String())
	}
	// Spoofing and promiscuous mode let the gateway terminate the guest's
	// connections to any address, which is how outbound traffic is forwarded.
	s.SetSpoofing(nicID, true)
	s.SetPromiscuousMode(nicID, true)
	prefix := netip.MustParsePrefix(subnet)
	s.SetRouteTable([]tcpip.Route{{
		Destination: tcpip.AddressWithPrefix{Address: addr4(prefix.Addr().String()), PrefixLen: prefix.Bits()}.Subnet(),
		NIC:         nicID,
	}})
	return s, nil
}

// addr4 converts a textual IPv4 address of the network layout.
func addr4(s string) tcpip.Address {
	return tcpip.AddrFrom4(netip.MustParseAddr(s).As4())
}

// newClock returns the clock of the network stack: Go's clock, with the
// monotonic time read from monotonicNanos if it is not nil.
func newClock(monotonicNanos func() int64) tcpip.Clock {
	if monotonicNanos == nil {
		return tcpip.NewStdClock()
	}
	return &monotonicClock{Clock: tcpip.NewStdClock(), nanos: monotonicNanos, base: monotonicNanos()}
}

// monotonicClock is Go's clock with NowMonotonic read from another source.
type monotonicClock struct {
	tcpip.Clock
	nanos func() int64
	base  int64
}

func (c *monotonicClock) NowMonotonic() tcpip.MonotonicTime {
	return tcpip.MonotonicTime{}.Add(time.Duration(c.nanos() - c.base))
}

// GuestMAC returns the MAC address that the guest's network card must use
// to be given the guest address by DHCP. It is always vm.GuestMAC.
func (n *Network) GuestMAC() net.HardwareAddr {
	return vm.GuestMAC()
}

// ServeQEMU connects the hypervisor to the network through conn, which
// carries the framing of QEMU's -netdev stream backend: each Ethernet frame
// preceded by its length as a 4-byte big-endian integer. It serves conn until
// conn is closed or ctx is cancelled. It returns nil when the hypervisor
// closes the connection.
//
// Only the first connection is served: the network belongs to one virtual
// machine, and no other process may join it. Later calls close conn and
// return an error.
func (n *Network) ServeQEMU(ctx context.Context, conn net.Conn) error {
	n.mu.Lock()
	connected, closed := n.connected, n.closed
	if !connected && !closed {
		n.connected = true
		n.conn = conn
		n.serving.Add(1)
	}
	n.mu.Unlock()
	if closed {
		_ = conn.Close()
		return fmt.Errorf("netstack: serve hypervisor connection: %w", net.ErrClosed)
	}
	if connected {
		_ = conn.Close()
		return errors.New("netstack: the hypervisor is already connected")
	}
	defer n.serving.Done()

	// The switch checks the context only between frames, so closing conn is
	// what interrupts a pending read.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	err := n.sw.Accept(ctx, conn, types.QemuProtocol)
	if n.closing.Err() != nil {
		return fmt.Errorf("netstack: serve hypervisor connection: %w", net.ErrClosed)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil || errors.Is(err, io.EOF) {
		return nil
	}
	return fmt.Errorf("netstack: serve hypervisor connection: %w", err)
}

// DialGuest connects to a TCP port of the guest through the network.
func (n *Network) DialGuest(ctx context.Context, port uint16) (net.Conn, error) {
	if n.closing.Err() != nil {
		return nil, fmt.Errorf("netstack: dial guest port %d: %w", port, net.ErrClosed)
	}
	addr := tcpip.FullAddress{NIC: nicID, Addr: addr4(guestIP), Port: port}
	conn, err := gonet.DialContextTCP(ctx, n.stack, addr, ipv4.ProtocolNumber)
	if err != nil {
		return nil, fmt.Errorf("netstack: dial guest port %d: %w", port, err)
	}
	return conn, nil
}

// Close shuts the network down: it disconnects the hypervisor, closes all
// connections through the network and stops its servers. Close is
// idempotent.
//
// Forwarded traffic may outlive Close on the host side: the upstream
// forwarders of gvisor-tap-vsock cannot be cancelled, so a host UDP socket
// can stay open for up to 90 seconds and a pending outbound TCP dial can
// take up to 30 seconds to give up. The agent process exits when the virtual
// machine stops, which bounds this.
func (n *Network) Close() error {
	n.mu.Lock()
	if n.closed {
		n.mu.Unlock()
		return nil
	}
	n.closed = true
	conn := n.conn
	n.mu.Unlock()

	n.close()
	// The receive loop delivers frames to the stack, so it must have
	// returned before the stack is destroyed.
	if conn != nil {
		_ = conn.Close()
	}
	n.serving.Wait()
	n.stack.Destroy()
	n.services.Wait()
	return nil
}
