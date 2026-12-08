package netstack_test

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"

	"github.com/CagoDev/cago/internal/netstack"
)

// testTimeout bounds every wait so that a broken network fails the test
// instead of hanging it. It is never reached when the network works.
//
// The tests use real time: gVisor parks its TCP processor goroutines in a
// state that testing/synctest does not consider durably blocked, so fake time
// never advances in a bubble that contains a gVisor stack.
const testTimeout = 5 * time.Second

func TestDialGuestReachesGuestListener(t *testing.T) {
	t.Parallel()
	n, g := newNetwork(t)
	g.setAddress(t, guestAddr)
	ln, err := gonet.ListenTCP(g.stack, tcpip.FullAddress{NIC: guestNIC, Addr: guestAddr, Port: 22}, ipv4.ProtocolNumber)
	if err != nil {
		t.Fatalf("guest ListenTCP: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	// The guest answers one message.
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		buf := make([]byte, 5)
		if _, err := io.ReadFull(c, buf); err != nil {
			return
		}
		_, _ = c.Write([]byte("PONG!"))
	}()

	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	conn, err := n.DialGuest(ctx, 22)
	if err != nil {
		t.Fatalf("DialGuest: %v", err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("ping!")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	got := make([]byte, 5)
	if _, err := io.ReadFull(conn, got); err != nil {
		t.Fatalf("Read: %v", err)
	}
	if string(got) != "PONG!" {
		t.Errorf("guest replied %q, want %q", got, "PONG!")
	}
}

func TestGuestResolvesGatewayNameThroughGatewayDNS(t *testing.T) {
	t.Parallel()
	_, g := newNetwork(t)
	g.setAddress(t, guestAddr)

	rcode, addr := g.lookupA(t, "gateway.cago.internal.")
	if rcode != rcodeSuccess {
		t.Fatalf("response code %d, want %d", rcode, rcodeSuccess)
	}
	if want := net.IPv4(192, 168, 127, 1); !addr.Equal(want) {
		t.Errorf("gateway.cago.internal resolved to %v, want %v", addr, want)
	}
}

func TestGuestMACIsOfferedGuestAddressByDHCP(t *testing.T) {
	t.Parallel()
	n, g := newNetwork(t)

	offer := g.discover(t, n.GuestMAC())
	if want := net.IPv4(192, 168, 127, 2); !offer.yourAddr.Equal(want) {
		t.Errorf("offered address %v, want %v", offer.yourAddr, want)
	}
	if want := net.IPv4(192, 168, 127, 1); !offer.router.Equal(want) {
		t.Errorf("offered router %v, want %v", offer.router, want)
	}
	if want := net.IPv4(192, 168, 127, 1); !offer.dnsServer.Equal(want) {
		t.Errorf("offered DNS server %v, want %v", offer.dnsServer, want)
	}
}

func TestGuestCannotReachHostLoopbackAddress(t *testing.T) {
	t.Parallel()
	_, g := newNetwork(t)
	g.setAddress(t, guestAddr)
	g.failFastARP(t)

	// gvproxy's default configuration maps the last address of the subnet to
	// the host's 127.0.0.1. Nothing in the network may answer for it.
	hostLoopback := tcpip.AddrFrom4([4]byte{192, 168, 127, 254})
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	conn, err := g.dial(ctx, hostLoopback, 8080)
	if err == nil {
		conn.Close()
		t.Fatal("guest connected to 192.168.127.254:8080")
	}
	// "No route to host" means no one answered ARP for the address. A
	// refused connection would mean the gateway had forwarded it to the host.
	if !strings.Contains(err.Error(), "no route to host") {
		t.Errorf("dial 192.168.127.254:8080: %v, want no route to host", err)
	}
}

// serve runs ServeQEMU on one end of an in-memory pipe and returns the other
// end and a channel that receives ServeQEMU's result.
func serve(ctx context.Context, n *netstack.Network) (vm net.Conn, served <-chan error) {
	hypervisor, vm := net.Pipe()
	result := make(chan error, 1)
	go func() { result <- n.ServeQEMU(ctx, hypervisor) }()
	return vm, result
}

// newBareNetwork creates a network with nothing connected to it.
func newBareNetwork(t *testing.T) *netstack.Network {
	t.Helper()
	n, err := netstack.New(netstack.Options{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = n.Close() })
	return n
}

// wait returns the result of ServeQEMU, failing the test if it does not
// return in time.
func wait(t *testing.T, served <-chan error) error {
	t.Helper()
	select {
	case err := <-served:
		return err
	case <-time.After(testTimeout):
		t.Fatal("ServeQEMU did not return")
		return nil
	}
}

func TestServeQEMUReturnsNilWhenHypervisorDisconnects(t *testing.T) {
	t.Parallel()
	n := newBareNetwork(t)
	vm, served := serve(context.Background(), n)

	_ = vm.Close()
	if err := wait(t, served); err != nil {
		t.Errorf("ServeQEMU = %v, want nil", err)
	}
}

func TestServeQEMUStopsWhenContextIsCancelled(t *testing.T) {
	t.Parallel()
	n := newBareNetwork(t)
	ctx, cancel := context.WithCancel(context.Background())
	vm, served := serve(ctx, n)
	defer vm.Close()

	cancel()
	if err := wait(t, served); !errors.Is(err, context.Canceled) {
		t.Errorf("ServeQEMU = %v, want %v", err, context.Canceled)
	}
	// The hypervisor sees the connection closed.
	if _, err := vm.Read(make([]byte, 1)); err == nil {
		t.Error("connection still open after ServeQEMU returned")
	}
}

func TestServeQEMUAcceptsOnlyTheFirstConnection(t *testing.T) {
	t.Parallel()
	n, g := newNetwork(t)
	g.setAddress(t, guestAddr)
	// The first connection is being served once the guest gets an answer.
	if rcode, _ := g.lookupA(t, "gateway.cago.internal."); rcode != rcodeSuccess {
		t.Fatalf("lookup through the first connection: response code %d", rcode)
	}

	second, secondServed := serve(context.Background(), n)
	defer second.Close()
	if err := wait(t, secondServed); err == nil {
		t.Error("second ServeQEMU = nil, want an error")
	}
	if _, err := second.Read(make([]byte, 1)); err == nil {
		t.Error("second connection still open")
	}
}

func TestCloseStopsServeQEMU(t *testing.T) {
	t.Parallel()
	n, err := netstack.New(netstack.Options{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	vm, served := serve(context.Background(), n)
	defer vm.Close()

	if err := n.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := wait(t, served); !errors.Is(err, net.ErrClosed) {
		t.Errorf("ServeQEMU = %v, want %v", err, net.ErrClosed)
	}
}

func TestDialGuestFailsAfterClose(t *testing.T) {
	t.Parallel()
	n, err := netstack.New(netstack.Options{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := n.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	conn, err := n.DialGuest(ctx, 22)
	if err == nil {
		conn.Close()
		t.Fatal("DialGuest after Close succeeded")
	}
	if !errors.Is(err, net.ErrClosed) {
		t.Errorf("DialGuest after Close = %v, want %v", err, net.ErrClosed)
	}
}

func TestCloseEndsGuestConnections(t *testing.T) {
	t.Parallel()
	n, g := newNetwork(t)
	g.setAddress(t, guestAddr)
	ln, err := gonet.ListenTCP(g.stack, tcpip.FullAddress{NIC: guestNIC, Addr: guestAddr, Port: 22}, ipv4.ProtocolNumber)
	if err != nil {
		t.Fatalf("guest ListenTCP: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	accepted := make(chan net.Conn, 1)
	go func() {
		if c, err := ln.Accept(); err == nil {
			accepted <- c
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	conn, err := n.DialGuest(ctx, 22)
	if err != nil {
		t.Fatalf("DialGuest: %v", err)
	}
	defer conn.Close()
	defer func() { (<-accepted).Close() }()

	if err := n.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(testTimeout))
	_, err = conn.Read(make([]byte, 1))
	if err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("Read after Close = %v, want the connection closed", err)
	}
}

// TestCloseLeavesNoGoroutinesRunning is not parallel: it counts all
// goroutines of the test binary, and parallel tests start only after the
// sequential ones have finished.
func TestCloseLeavesNoGoroutinesRunning(t *testing.T) {
	// The first use of a package may start goroutines that live as long as
	// the process; they are not leaks of the network.
	useNetwork(t)
	before := runtime.NumGoroutine()

	useNetwork(t)

	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	for runtime.NumGoroutine() > before {
		if ctx.Err() != nil {
			buf := make([]byte, 1<<20)
			t.Fatalf("%d goroutines before, %d after Close:\n%s",
				before, runtime.NumGoroutine(), buf[:runtime.Stack(buf, true)])
		}
		runtime.Gosched()
	}
}

// useNetwork creates a network, connects a guest, exchanges data with it,
// and closes everything again.
func useNetwork(t *testing.T) {
	t.Helper()
	n, err := netstack.New(netstack.Options{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	hypervisor, vm := net.Pipe()
	served := make(chan error, 1)
	go func() { served <- n.ServeQEMU(context.Background(), hypervisor) }()
	g := startGuest(t, vm, n.GuestMAC())
	g.setAddress(t, guestAddr)
	ln, err := gonet.ListenTCP(g.stack, tcpip.FullAddress{NIC: guestNIC, Addr: guestAddr, Port: 22}, ipv4.ProtocolNumber)
	if err != nil {
		t.Fatalf("guest ListenTCP: %v", err)
	}
	accepted := make(chan struct{})
	go func() {
		defer close(accepted)
		if c, err := ln.Accept(); err == nil {
			_, _ = c.Write([]byte("x"))
			_ = c.Close()
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	conn, err := n.DialGuest(ctx, 22)
	if err != nil {
		t.Fatalf("DialGuest: %v", err)
	}
	if _, err := io.ReadFull(conn, make([]byte, 1)); err != nil {
		t.Errorf("Read: %v", err)
	}
	_ = conn.Close()
	<-accepted
	_ = ln.Close()

	if err := n.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	<-served
	g.stop()
}

func TestGatewayDNSHasNoNameForTheHost(t *testing.T) {
	t.Parallel()
	_, g := newNetwork(t)
	g.setAddress(t, guestAddr)

	if rcode, addr := g.lookupA(t, "host.cago.internal."); rcode != rcodeNXDomain {
		t.Errorf("host.cago.internal: response code %d (address %v), want %d", rcode, addr, rcodeNXDomain)
	}
}

func TestDialGuestFailsWhenGuestPortIsClosed(t *testing.T) {
	t.Parallel()
	n, g := newNetwork(t)
	g.setAddress(t, guestAddr)

	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	conn, err := n.DialGuest(ctx, 22)
	if err == nil {
		conn.Close()
		t.Fatal("DialGuest to a closed port succeeded")
	}
	if !strings.Contains(err.Error(), "refused") {
		t.Errorf("DialGuest = %v, want connection refused", err)
	}
}
