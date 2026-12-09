// Package app implements the use cases of Cago: listing, creating,
// updating, deleting, starting and stopping virtual machines, entering them
// and running commands in them. It is the only business entry point of the
// CLI and the TUI.
//
// A running virtual machine is served by its agent, a separate process that
// app reaches only through the agent protocol (package api). How the agent is
// started and reached is supplied by the caller (Config.LaunchAgent and
// Config.DialAgent), so that tests can run the real agent in-process.
package app

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"

	"github.com/CagoDev/cago/internal/image"
	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/platform"
	"github.com/CagoDev/cago/internal/seed"
	"github.com/CagoDev/cago/internal/store"
	"github.com/CagoDev/cago/internal/vm"
	"golang.org/x/crypto/ssh"
)

// Config holds what a Service needs. All fields are required.
type Config struct {
	// Store is the data directory. It must be on NTFS (on Windows): the
	// user's private key is published with a hard link, and the SSH and
	// data directories are restricted to the current user with ACLs.
	Store *store.Store
	// Image is the base image of new virtual machines, pinned by the caller.
	Image image.Source
	// HTTPClient downloads the base image.
	HTTPClient *http.Client
	// CreateDisk creates the system disk of a new virtual machine at disk:
	// a copy-on-write image of the given size backed by the base image at
	// base. In production it is qemu.CreateDisk with the bundled QEMU.
	CreateDisk func(ctx context.Context, base, disk string, size vm.Size) error
	// LaunchAgent starts the agent of the virtual machine called name and
	// returns without waiting for it to be ready; in production it spawns
	// the detached `cago agent <name>` process. An agent that finds another
	// one running for the same virtual machine exits; LaunchAgent may report
	// that with an error wrapping platform.ErrLocked.
	LaunchAgent func(ctx context.Context, name vm.Name) error
	// DialAgent connects to the agent of the virtual machine called name, in
	// production through its named pipe. It fails if no agent serves it.
	DialAgent func(ctx context.Context, name vm.Name) (net.Conn, error)
}

// Service carries out the use cases. It holds no state of its own besides
// its configuration and is safe for concurrent use.
type Service struct {
	cfg   Config
	cache *image.Cache
}

// New returns a Service for cfg.
func New(cfg Config) (*Service, error) {
	switch {
	case cfg.Store == nil:
		return nil, errors.New("app: no store")
	case cfg.Image.URL == "" || cfg.Image.SHA512 == "":
		return nil, errors.New("app: no base image")
	case cfg.HTTPClient == nil:
		return nil, errors.New("app: no HTTP client")
	case cfg.CreateDisk == nil:
		return nil, errors.New("app: no CreateDisk")
	case cfg.LaunchAgent == nil:
		return nil, errors.New("app: no LaunchAgent")
	case cfg.DialAgent == nil:
		return nil, errors.New("app: no DialAgent")
	}
	return &Service{cfg: cfg, cache: image.New(cfg.Store.ImagesDir(), cfg.HTTPClient)}, nil
}

// Info describes a virtual machine in the result of List.
type Info struct {
	Name vm.Name
	Spec vm.Spec
	// State is the lifecycle state.
	State vm.State
	// Err is why the virtual machine last failed, or nil if it did not. It
	// is kept until the next start. It comes from the agent or the runtime
	// state, restored so that Localizer.Error translates it; several
	// failures are combined with errors.Join.
	Err error
}

// List returns every virtual machine, sorted by name. Entries of the data
// directory that are not valid virtual machines, and virtual machines whose
// configuration cannot be read, are skipped and described in problems; err
// is set only if the data directory cannot be read at all.
func (s *Service) List(ctx context.Context) (infos []Info, problems []error, err error) {
	names, problems, err := s.cfg.Store.List()
	if err != nil {
		return nil, nil, err
	}
	for _, n := range names {
		spec, err := s.cfg.Store.Load(n)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		info := Info{Name: n, Spec: spec}
		st, err := s.cfg.Store.LoadState(n)
		if err != nil {
			problems = append(problems, err)
		}
		info.State, info.Err = st.State, st.Err
		// A recorded state other than Stopped is stale if the agent that
		// recorded it no longer answers: it has died.
		if st.State != vm.Stopped {
			info.State = vm.Stopped
			if status, ok := s.status(ctx, n); ok {
				info.State, info.Err = status.State, status.Err
			}
		}
		infos = append(infos, info)
	}
	return infos, problems, nil
}

// CreateProgress reports how far Create has got.
type CreateProgress struct {
	// Stage is vm.StageDownloadingImage or vm.StageCreatingDisk.
	Stage vm.Stage
	// Done and Total are, while downloading the image, the number of bytes
	// downloaded so far and the size of the image, or -1 if it is unknown.
	// They are zero for the other stages.
	Done, Total int64
}

// Create creates the virtual machine called name with the hardware spec,
// stopped. progress, if not nil, is called while Create downloads the base
// image (vm.StageDownloadingImage, repeatedly, with the bytes downloaded;
// not at all if the image is cached) and when it starts creating the disk
// (vm.StageCreatingDisk).
//
// On first use Create generates the user's SSH key pair. It downloads the
// base image unless it is cached, generates the guest's SSH host key and
// records it, writes the cloud-init seed, creates the disk and marks the
// first boot as pending, so that it runs the first-boot hooks. If the
// virtual machine exists, the error wraps ErrExists; if another operation
// holds its lock, for example another Create, it wraps ErrBusy. An invalid
// name or spec is reported before anything is done. If a later step fails,
// everything created for the virtual machine is removed again. Create
// holds the lock of the virtual machine's agent throughout, so the virtual
// machine cannot be started or deleted before it is complete.
func (s *Service) Create(ctx context.Context, name vm.Name, spec vm.Spec, progress func(CreateProgress)) (err error) {
	if name.IsZero() {
		return fmt.Errorf("create: %w: name is empty", vm.ErrInvalidName)
	}
	if err := spec.Validate(); err != nil {
		return failed(msgCreateFailed, name, err)
	}
	// Checked before the download; store.Create checks again.
	// Holding the agent's lock keeps the virtual machine from being started
	// or deleted while its files are incomplete, also while they are
	// removed again after a failure.
	lock, err := s.lockPath(name)
	if err != nil {
		return failed(msgCreateFailed, name, err)
	}
	unlock, err := platform.TryLock(lock)
	if errors.Is(err, platform.ErrLocked) {
		if _, loadErr := s.cfg.Store.Load(name); loadErr == nil {
			return failed(msgCreateFailed, name, ErrExists)
		}
		return failed(msgCreateFailed, name, ErrBusy)
	}
	if err != nil {
		return failed(msgCreateFailed, name, err)
	}
	defer func() { err = errors.Join(err, unlock()) }()
	switch _, err := s.cfg.Store.Load(name); {
	case err == nil:
		return failed(msgCreateFailed, name, ErrExists)
	case !errors.Is(err, ErrNotFound):
		return failed(msgCreateFailed, name, err)
	}
	if progress == nil {
		progress = func(CreateProgress) {}
	}
	_, userPub, err := s.userKey()
	if err != nil {
		return failed(msgCreateFailed, name, err)
	}
	base, err := s.cache.Ensure(ctx, s.cfg.Image, func(done, total int64) {
		progress(CreateProgress{Stage: vm.StageDownloadingImage, Done: done, Total: total})
	})
	if err != nil {
		return failed(msgCreateFailed, name, err)
	}
	if err := s.cfg.Store.Create(name, spec); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, s.cfg.Store.Delete(name))
		}
	}()
	p := s.cfg.Store.VMPaths(name)
	// Everything written below, the seed with the private host key in
	// particular, is created inside the restricted directory.
	if err := restrictToCurrentUser(p.DataDir); err != nil {
		return failed(msgCreateFailed, name, err)
	}
	if err := writeSeed(name, p, userPub); err != nil {
		return failed(msgCreateFailed, name, err)
	}
	progress(CreateProgress{Stage: vm.StageCreatingDisk})
	if err := s.cfg.CreateDisk(ctx, base, p.Disk, spec.Disk); err != nil {
		return failed(msgCreateFailed, name, l10n.Wrap(err, msgCreateDiskFailed, nil))
	}
	// Written last, into the complete virtual machine: its first boot runs
	// the first-boot hooks (hooks.md §3). Without the marker they would
	// never run, so failing to write it fails the creation.
	if err := s.cfg.Store.MarkFirstBootPending(name); err != nil {
		return failed(msgCreateFailed, name, err)
	}
	return nil
}

// writeSeed generates the guest's SSH host key, records its public half in
// p.KnownHosts and writes the cloud-init seed for the virtual machine called
// name to p.CIData. The seed contains the private host key; the data
// directory, which it inherits its permissions from, is restricted to the
// current user already.
func writeSeed(name vm.Name, p store.VMPaths, userPub ssh.PublicKey) error {
	_, hostKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return l10n.Wrap(err, msgGenerateHostKey, nil)
	}
	hostPub, err := ssh.NewPublicKey(hostKey.Public())
	if err != nil {
		return l10n.Wrap(err, msgGenerateHostKey, nil)
	}
	if err := os.WriteFile(p.KnownHosts, ssh.MarshalAuthorizedKey(hostPub), 0o644); err != nil {
		return l10n.Wrap(err, msgRecordHostKey, nil)
	}
	image, err := seed.Build(seed.Config{
		InstanceID:    name.String() + "-" + rand.Text(),
		Hostname:      hostname(name),
		MACAddress:    vm.GuestMAC(),
		AuthorizedKey: userPub,
		HostKey:       hostKey,
	})
	if err != nil {
		return err
	}
	if err := os.WriteFile(p.CIData, image, 0o600); err != nil {
		return l10n.Wrap(err, msgWriteSeed, nil)
	}
	return nil
}

// hostname returns the guest host name for the virtual machine called name:
// the name itself, without the trailing hyphens that a virtual machine name
// may have but a host name may not.
func hostname(name vm.Name) string {
	return strings.TrimRight(name.String(), "-")
}

// Update replaces the hardware spec of the virtual machine called name with
// spec. The disk can only grow. Update only records the new spec: the
// agent's entry point applies it, growing the disk if needed, when it
// starts the virtual machine. A running virtual machine therefore keeps its
// current hardware until its next start; running reports whether that is
// the case, so that the caller can say so.
func (s *Service) Update(ctx context.Context, name vm.Name, spec vm.Spec) (running bool, err error) {
	current, err := s.cfg.Store.Load(name)
	if err != nil {
		return false, err
	}
	if err := current.ValidateUpdate(spec); err != nil {
		return false, failed(msgUpdateFailed, name, err)
	}
	if err := s.cfg.Store.Save(name, spec); err != nil {
		return false, err
	}
	st, ok := s.status(ctx, name)
	return ok && st.State != vm.Stopped, nil
}
