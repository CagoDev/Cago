package netstack

import (
	"net/netip"
	"testing"

	"gvisor.dev/gvisor/pkg/tcpip"
)

func TestForwardable(t *testing.T) {
	t.Parallel()
	tests := []struct {
		dst  string
		want bool
	}{
		{"8.8.8.8", true},
		{"1.1.1.1", true},
		{"10.0.0.1", true},     // private networks of the host are reachable
		{"192.168.1.10", true}, // including a home router
		{"192.168.126.255", true},
		{"192.168.128.0", true},
		{"223.255.255.255", true},
		{"0.0.0.0", false}, // the host itself
		{"0.1.2.3", false},
		{"127.0.0.1", false},
		{"127.255.255.254", false},
		{"169.254.169.254", false}, // cloud metadata services
		{"169.254.0.1", false},
		{"224.0.0.1", false},
		{"239.255.255.250", false},
		{"240.0.0.1", false},
		{"255.255.255.255", false},
		{"192.168.127.0", false}, // the network's own subnet
		{"192.168.127.1", false},
		{"192.168.127.2", false},
		{"192.168.127.254", false},
		{"192.168.127.255", false},
	}
	for _, tt := range tests {
		dst := tcpip.AddrFrom4(netip.MustParseAddr(tt.dst).As4())
		if got := forwardable(dst); got != tt.want {
			t.Errorf("forwardable(%s) = %v, want %v", tt.dst, got, tt.want)
		}
	}
	if forwardable(tcpip.AddrFrom16(netip.MustParseAddr("2001:db8::1").As16())) {
		t.Error("forwardable(2001:db8::1) = true, want false")
	}
}
