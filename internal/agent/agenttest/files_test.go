package agenttest_test

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

func TestFilesListsTheRegularFilesOfADirectory(t *testing.T) {
	t.Parallel()
	k := newKeys(t)
	m := startMachine(t, k.config())
	c := connect(t, m, k)
	if got := m.Files("/tmp"); got != nil {
		t.Errorf("Files(/tmp) of a new machine = %q, want nil", got)
	}
	const setup = "echo > /tmp/b; echo > /tmp/a; echo > /home/cago/h; " +
		"sudo mkdir -p -- /tmp/d && sudo chown cago:cago -- /tmp/d && echo > /tmp/d/x"
	if r := run(t, c, setup, ""); r.status != 0 {
		t.Fatalf("%s: %+v", setup, r)
	}
	for _, tc := range []struct {
		dir  string
		want []string
	}{
		{"/tmp", []string{"/tmp/a", "/tmp/b"}}, // not the directory d, nor d/x below it
		{"/tmp/", []string{"/tmp/a", "/tmp/b"}},
		{"/home/cago/../../tmp", []string{"/tmp/a", "/tmp/b"}},
		{"/tmp/d", []string{"/tmp/d/x"}},
		{"/home/cago", []string{"/home/cago/h"}},
		{"/", nil},
		{"/nope", nil},
		{"/tmp/a", nil}, // a file, not a directory
		{"tmp", nil},    // not absolute
	} {
		if got := m.Files(tc.dir); !slices.Equal(got, tc.want) {
			t.Errorf("Files(%q) = %q, want %q", tc.dir, got, tc.want)
		}
	}
	if r := run(t, c, "rm /tmp/a", ""); r.status != 0 {
		t.Fatalf("rm: %+v", r)
	}
	if got, want := m.Files("/tmp"), []string{"/tmp/b"}; !slices.Equal(got, want) {
		t.Errorf("Files(/tmp) after rm = %q, want %q", got, want)
	}
}

func TestFilesWhileCommandsWrite(t *testing.T) {
	t.Parallel()
	k := newKeys(t)
	m := startMachine(t, k.config())
	c := connect(t, m, k)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 100 {
			m.Files("/tmp")
		}
	}()
	run(t, c, "echo 1 > /tmp/1; echo 2 > /tmp/2; rm -f /tmp/1", "")
	<-done
	if got, want := m.Files("/tmp"), []string{"/tmp/2"}; !slices.Equal(got, want) {
		t.Errorf("Files(/tmp) = %q, want %q", got, want)
	}
}

func TestFilesAcrossRebootAndStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newKeys(t)
		cfg := k.config()
		cfg.BootDelay = 10 * time.Second
		cfg.ShutdownDelay = 2 * time.Second
		m := startMachine(t, cfg)
		<-time.After(cfg.BootDelay)
		c := connect(t, m, k)
		run(t, c, "echo > /tmp/t; echo > /home/cago/h", "")

		startSession(t, c, false, "sudo reboot")
		waitDropped(t, c)
		synctest.Wait() // the reboot empties /tmp after dropping the connections
		if got := m.Files("/tmp"); got != nil {
			t.Errorf("Files(/tmp) after a reboot = %q, want nil: /tmp is a tmpfs", got)
		}
		if got, want := m.Files("/home/cago"), []string{"/home/cago/h"}; !slices.Equal(got, want) {
			t.Errorf("Files(/home/cago) after a reboot = %q, want %q", got, want)
		}

		<-time.After(cfg.BootDelay + cfg.ShutdownDelay)
		c = connect(t, m, k)
		run(t, c, "echo > /tmp/left", "")
		if err := m.Stop(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got, want := m.Files("/tmp"), []string{"/tmp/left"}; !slices.Equal(got, want) {
			t.Errorf("Files(/tmp) after Stop = %q, want %q: what the run left", got, want)
		}
	})
}
