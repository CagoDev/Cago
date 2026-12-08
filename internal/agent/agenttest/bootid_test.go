package agenttest_test

import (
	"regexp"
	"testing"
	"testing/synctest"
	"time"
)

// bootIDPattern is the format of Linux's /proc/sys/kernel/random/boot_id: a
// random UUID followed by a newline.
var bootIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}\n$`)

func TestBootIDChangesOnlyOnReboot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newKeys(t)
		cfg := k.config()
		cfg.BootDelay = 10 * time.Second
		cfg.ShutdownDelay = 2 * time.Second
		m := startMachine(t, cfg)
		<-time.After(cfg.BootDelay)
		c := connect(t, m, k)

		const command = "cat /proc/sys/kernel/random/boot_id"
		first := run(t, c, command, "")
		if first.status != 0 || !bootIDPattern.MatchString(first.stdout) {
			t.Fatalf("%s: %+v, want a boot ID", command, first)
		}
		if again := run(t, c, command, ""); again.stdout != first.stdout {
			t.Errorf("boot ID changed without a reboot: %q, then %q", first.stdout, again.stdout)
		}

		startSession(t, c, false, "sudo reboot")
		waitDropped(t, c)
		<-time.After(cfg.BootDelay + cfg.ShutdownDelay)
		c = connect(t, m, k)
		after := run(t, c, command, "")
		if after.status != 0 || !bootIDPattern.MatchString(after.stdout) {
			t.Fatalf("%s after the reboot: %+v, want a boot ID", command, after)
		}
		if after.stdout == first.stdout {
			t.Errorf("boot ID %q unchanged by the reboot", after.stdout)
		}
	})
}
