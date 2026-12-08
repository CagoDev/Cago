package qemu

import "testing"

func TestCheckVersionAcceptsBundledQEMU(t *testing.T) {
	t.Parallel()

	// Output of the bundled build, architecture.md §4.7.1.
	out := "QEMU emulator version 11.1.93 (cago-whpx-nested)\r\n" +
		"Copyright (c) 2003-2026 Fabrice Bellard and the QEMU Project developers\r\n"
	if err := checkVersion([]byte(out)); err != nil {
		t.Errorf("checkVersion: %v", err)
	}
}

func TestCheckVersionRejectsOtherBuilds(t *testing.T) {
	t.Parallel()

	tests := []struct{ name, out string }{
		{"empty", ""},
		{"upstream build", "QEMU emulator version 11.1.93\nCopyright (c) 2003-2026\n"},
		{"distribution build", "QEMU emulator version 10.0.0 (Debian 1:10.0.0+ds-1)\n"},
		{"longer identifier", "QEMU emulator version 11.1.93 (cago-whpx-nested2)\n"},
		{"identifier not on the version line", "QEMU emulator version 11.1.93\n(cago-whpx-nested)\n"},
		{"not QEMU", "qemu-img version 11.1.93 (cago-whpx-nested)\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if err := checkVersion([]byte(tt.out)); err == nil {
				t.Errorf("checkVersion(%q) = nil, want an error", tt.out)
			}
		})
	}
}
