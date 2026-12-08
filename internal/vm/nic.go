package vm

import "net"

// GuestMAC returns the MAC address of every VM's network card. Each VM has a
// user-mode network of its own, so all VMs can use the same address: the
// network stack reserves the guest's IP address for it, and cloud-init
// matches the network card by it. It is a locally administered unicast
// address. The caller may modify the returned slice.
func GuestMAC() net.HardwareAddr {
	return net.HardwareAddr{0x5a, 0x94, 0xef, 0xe4, 0x0c, 0xee}
}
