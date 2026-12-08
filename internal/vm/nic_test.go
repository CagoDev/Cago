package vm_test

import (
	"testing"

	"github.com/CagoDev/cago/internal/vm"
)

func TestGuestMAC(t *testing.T) {
	t.Parallel()

	mac := vm.GuestMAC()
	if got, want := mac.String(), "5a:94:ef:e4:0c:ee"; got != want {
		t.Fatalf("GuestMAC() = %s, want %s", got, want)
	}
	if mac[0]&1 != 0 {
		t.Errorf("GuestMAC() = %s is a multicast address", mac)
	}
	if mac[0]&2 == 0 {
		t.Errorf("GuestMAC() = %s is not locally administered", mac)
	}

	mac[0] = 0
	if vm.GuestMAC()[0] == 0 {
		t.Error("modifying the returned address changed later results")
	}
}
