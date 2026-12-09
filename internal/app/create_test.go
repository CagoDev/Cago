package app_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/CagoDev/cago/internal/app"
	"github.com/CagoDev/cago/internal/image"
	"github.com/CagoDev/cago/internal/platform"
	"github.com/CagoDev/cago/internal/store"
	"github.com/CagoDev/cago/internal/vm"
	"golang.org/x/crypto/ssh"
)

func TestCreateAddsAStoppedVMToTheList(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := name(t, "work")
		spec := vm.Spec{CPUs: 4, Memory: 8 * vm.GiB, Disk: 40 * vm.GiB}
		if err := e.svc.Create(context.Background(), n, spec, nil); err != nil {
			t.Fatalf("Create: %v", err)
		}
		got := e.info(n)
		if got.Spec != spec || got.State != vm.Stopped || got.Err != nil {
			t.Errorf("List entry = %+v, want spec %+v, stopped, no error", got, spec)
		}
	})
}

func TestCreateDownloadsTheImageAndCreatesTheDisk(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := name(t, "work")
		var reports []app.CreateProgress
		progress := func(p app.CreateProgress) { reports = append(reports, p) }
		if err := e.svc.Create(context.Background(), n, vm.DefaultSpec(), progress); err != nil {
			t.Fatalf("Create: %v", err)
		}
		size := int64(len(e.image))
		if len(reports) < 2 || reports[0].Stage != vm.StageDownloadingImage ||
			reports[len(reports)-2] != (app.CreateProgress{Stage: vm.StageDownloadingImage, Done: size, Total: size}) ||
			reports[len(reports)-1] != (app.CreateProgress{Stage: vm.StageCreatingDisk}) {
			t.Errorf("progress = %+v, want the download up to %d of %d bytes, then creating-disk", reports, size, size)
		}

		// With the image cached, nothing is downloaded.
		reports = nil
		if err := e.svc.Create(context.Background(), name(t, "other"), vm.DefaultSpec(), progress); err != nil {
			t.Fatalf("second Create: %v", err)
		}
		if want := []app.CreateProgress{{Stage: vm.StageCreatingDisk}}; !slices.Equal(reports, want) {
			t.Errorf("progress with a cached image = %+v, want %+v", reports, want)
		}
		calls := e.diskCalls()
		if len(calls) != 2 {
			t.Fatalf("CreateDisk called %d times, want 2", len(calls))
		}
		c := calls[0]
		if c.disk != e.store.VMPaths(n).Disk || c.size != vm.DefaultSpec().Disk {
			t.Errorf("CreateDisk(disk %q, size %v), want disk %q, size %v", c.disk, c.size, e.store.VMPaths(n).Disk, vm.DefaultSpec().Disk)
		}
		base, err := os.ReadFile(c.base)
		if err != nil {
			t.Fatalf("read base image: %v", err)
		}
		if !bytes.Equal(base, e.image) {
			t.Errorf("base image = %q, want the downloaded image %q", base, e.image)
		}
		if rel, err := filepath.Rel(e.store.ImagesDir(), c.base); err != nil || strings.HasPrefix(rel, "..") {
			t.Errorf("base image %q is not in the image cache %q", c.base, e.store.ImagesDir())
		}
	})
}

func TestCreateMakesTheUserKeyPairOnceAndReusesTheImage(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		e.create("one")
		privPath := filepath.Join(e.store.SSHDir(), "id_ed25519")
		priv, err := os.ReadFile(privPath)
		if err != nil {
			t.Fatalf("read private key: %v", err)
		}
		signer, err := ssh.ParsePrivateKey(priv)
		if err != nil {
			t.Fatalf("private key is not an OpenSSH private key: %v", err)
		}
		pubLine, err := os.ReadFile(privPath + ".pub")
		if err != nil {
			t.Fatalf("read public key: %v", err)
		}
		pub, _, _, _, err := ssh.ParseAuthorizedKey(pubLine)
		if err != nil {
			t.Fatalf("public key is not an authorized_keys line: %v", err)
		}
		if !bytes.Equal(pub.Marshal(), signer.PublicKey().Marshal()) || pub.Type() != ssh.KeyAlgoED25519 {
			t.Errorf("public key %q does not belong to the ed25519 private key", pubLine)
		}

		e.create("two")
		again, err := os.ReadFile(privPath)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(again, priv) {
			t.Error("the second Create replaced the user's private key")
		}
		if n := e.requests.Load(); n != 1 {
			t.Errorf("image requested %d times, want 1 (cached)", n)
		}
	})
}

func TestCreateRejectsInvalidInputBeforeDoingAnything(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		desc     string
		zeroName bool
		spec     vm.Spec
		want     error
	}{
		{"invalid spec", false, vm.Spec{CPUs: 0, Memory: vm.GiB, Disk: 20 * vm.GiB}, vm.ErrInvalidSpec},
		{"zero name", true, vm.DefaultSpec(), vm.ErrInvalidName},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e := newEnv(t)
				n := name(t, "work")
				if tc.zeroName {
					n = vm.Name{}
				}
				if err := e.svc.Create(context.Background(), n, tc.spec, nil); !errors.Is(err, tc.want) {
					t.Fatalf("Create = %v, want %v", err, tc.want)
				}
				if n := e.requests.Load(); n != 0 {
					t.Errorf("image requested %d times, want 0", n)
				}
				if infos, _, _ := e.svc.List(context.Background()); len(infos) != 0 {
					t.Errorf("List = %+v, want none", infos)
				}
			})
		})
	}
}

func TestCreateFailsIfTheVMExists(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.create("work")
		known, err := os.ReadFile(e.store.VMPaths(n).KnownHosts)
		if err != nil {
			t.Fatal(err)
		}
		other := vm.DefaultSpec()
		other.CPUs = 8
		if err := e.svc.Create(context.Background(), n, other, nil); !errors.Is(err, store.ErrExists) {
			t.Fatalf("second Create = %v, want store.ErrExists", err)
		}
		if got := e.info(n).Spec; got != vm.DefaultSpec() {
			t.Errorf("spec after the failed Create = %+v, want it unchanged", got)
		}
		if again, err := os.ReadFile(e.store.VMPaths(n).KnownHosts); err != nil || !bytes.Equal(again, known) {
			t.Errorf("known_hosts after the failed Create changed (err %v)", err)
		}
		if got := len(e.diskCalls()); got != 1 {
			t.Errorf("CreateDisk called %d times, want 1", got)
		}
	})
}

func TestCreateRemovesTheVMIfTheDiskCannotBeCreated(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		e.diskErr = errors.New("qemu-img: disk full")
		n := name(t, "work")
		err := e.svc.Create(context.Background(), n, vm.DefaultSpec(), nil)
		if err == nil || !strings.Contains(err.Error(), "disk full") {
			t.Fatalf("Create = %v, want the disk error", err)
		}
		checkDeleted(t, e, n)
		// The name can be used again.
		e.diskErr = nil
		e.create("work")
	})
}

func TestCreateFailsOnACorruptImage(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		e.image = bytes.ToUpper(e.image) // same size, other content
		n := name(t, "work")
		if err := e.svc.Create(context.Background(), n, vm.DefaultSpec(), nil); !errors.Is(err, image.ErrChecksumMismatch) {
			t.Fatalf("Create = %v, want image.ErrChecksumMismatch", err)
		}
		checkDeleted(t, e, n)
		if got := len(e.diskCalls()); got != 0 {
			t.Errorf("CreateDisk called %d times, want 0", got)
		}
	})
}

func TestCreateMarksTheFirstBootPending(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.create("work")
		if pending, err := e.store.FirstBootPending(n); err != nil || !pending {
			t.Errorf("FirstBootPending after Create = %v, %v; want true, nil", pending, err)
		}
	})
}

func TestCreateRemovesTheVMIfTheFirstBootMarkerCannotBeWritten(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var e *env
		n := name(t, "work")
		// A directory in the way of the marker makes writing it fail.
		e = newEnv(t, func(cfg *app.Config) {
			cfg.CreateDisk = func(ctx context.Context, base, disk string, size vm.Size) error {
				if err := e.createDisk(ctx, base, disk, size); err != nil {
					return err
				}
				marker := e.store.VMPaths(n).FirstBootPending
				return os.MkdirAll(filepath.Join(marker, "in-the-way"), 0o755)
			}
		})
		if err := e.svc.Create(context.Background(), n, vm.DefaultSpec(), nil); err == nil {
			t.Fatal("Create succeeded, want the error of writing the marker")
		}
		checkDeleted(t, e, n)
	})
}

func TestCreateAcceptsANameThatIsNoHostName(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		e.start("work--") // a host name cannot end with '-'
	})
}

// createHeld starts creating the virtual machine s with disk creation held,
// and returns once the creation waits for the disk. release lets it go on;
// the result of Create is sent on done.
func createHeld(t *testing.T, e *env, s string) (n vm.Name, release func(), done <-chan error) {
	t.Helper()
	n = name(t, s)
	gate := make(chan struct{})
	e.mu.Lock()
	e.diskGate = gate
	e.mu.Unlock()
	result := make(chan error, 1)
	go func() { result <- e.svc.Create(context.Background(), n, vm.DefaultSpec(), nil) }()
	synctest.Wait()
	return n, func() { close(gate) }, result
}

func TestStartDuringCreateWaitsForTheCompleteVM(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n, release, created := createHeld(t, e, "work")
		started := make(chan error, 1)
		go func() { started <- e.svc.Start(context.Background(), n, nil) }()
		synctest.Sleep(5 * time.Second)
		if got := e.agents.launches.Load(); got != 0 {
			t.Fatalf("agents launched while the VM was being created = %d, want 0", got)
		}
		release()
		if err := <-created; err != nil {
			t.Fatalf("Create: %v", err)
		}
		if err := <-started; err != nil {
			t.Fatalf("Start: %v", err)
		}
		if _, err := os.Stat(e.store.VMPaths(n).Disk); err != nil {
			t.Errorf("disk of the started VM: %v", err)
		}
	})
}

func TestStartDuringAFailingCreateFindsNoVM(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		e.diskErr = errors.New("qemu-img: disk full")
		n, release, created := createHeld(t, e, "work")
		started := make(chan error, 1)
		go func() { started <- e.svc.Start(context.Background(), n, nil) }()
		synctest.Sleep(5 * time.Second)
		release()
		if err := <-created; err == nil {
			t.Fatal("Create succeeded")
		}
		if err := <-started; !errors.Is(err, app.ErrNotFound) {
			t.Errorf("Start = %v, want app.ErrNotFound", err)
		}
		if got := e.agents.launches.Load(); got != 0 {
			t.Errorf("agents launched = %d, want 0", got)
		}
	})
}

func TestConcurrentCreateOfTheSameName(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n, release, created := createHeld(t, e, "work")
		// The first Create has stored the VM already.
		if err := e.svc.Create(context.Background(), n, vm.DefaultSpec(), nil); !errors.Is(err, app.ErrExists) {
			t.Errorf("second Create = %v, want app.ErrExists", err)
		}
		release()
		if err := <-created; err != nil {
			t.Fatalf("first Create: %v", err)
		}

		// Before anything is stored, for example while the image is
		// downloaded, only the lock is held.
		other := name(t, "other")
		unlock, err := platform.TryLock(e.lockPath(other))
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		if err := e.svc.Create(context.Background(), other, vm.DefaultSpec(), nil); !errors.Is(err, app.ErrBusy) {
			t.Errorf("Create while its lock is held = %v, want app.ErrBusy", err)
		}
	})
}

func TestCreateOfARunningVMSaysItExists(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		n := e.start("work")
		if err := e.svc.Create(context.Background(), n, vm.DefaultSpec(), nil); !errors.Is(err, app.ErrExists) {
			t.Errorf("Create = %v, want app.ErrExists", err)
		}
	})
}
