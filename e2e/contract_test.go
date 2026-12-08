//go:build e2e && windows

package e2e

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/CagoDev/cago/internal/agent"
	"github.com/CagoDev/cago/internal/agent/agenttest"
	"github.com/CagoDev/cago/internal/platform"
	"github.com/CagoDev/cago/internal/qemu"
	"golang.org/x/crypto/ssh"
)

// contractTimeout bounds each wait of the machine contract. The first boot
// installs sshfs from the network (architecture §4.6.3).
const contractTimeout = 6 * time.Minute

// slowCase is how long a contract case may take before its logs are shown
// even though it passed.
const slowCase = 2 * time.Minute

// qemuExe is the executable of the QEMU process that a qemu.Machine starts.
const qemuExe = "qemu-system-x86_64.exe"

// TestMachineContract runs the virtual machine contract (code-structure.md
// §6.5) against qemu.Machine, in the test process, without an agent.
//
// The files of one virtual machine are created with app.Service.Create;
// every case gets a new qemu.Machine on them. The contract runs its cases
// one after the other and stops each machine at the end of its case, so the
// machines never use the disk at the same time. Only the first case boots
// the guest for the first time (cloud-init installs sshfs); the others boot
// a provisioned guest. The crash case comes last of those that boot, so the
// killed QEMU does not leave a disk that a later case depends on.
func TestMachineContract(t *testing.T) {
	e := setup(t)
	name := mustName(t, "contract")
	spec := smallSpec()
	e.create(t, name, spec)
	p := e.store.VMPaths(name)
	if err := os.MkdirAll(p.Logs, 0o755); err != nil {
		t.Fatal(err)
	}

	userKey, hostKey := guestKeys(t, e, p.KnownHosts)
	cfg := qemu.Config{
		Dir:            e.qemuDir,
		Spec:           spec,
		Disk:           p.Disk,
		Seed:           p.CIData,
		SerialLog:      filepath.Join(p.Logs, "serial.log"),
		ErrorLog:       filepath.Join(p.Logs, "qemu.log"),
		MonotonicNanos: platform.MonotonicNanos,
	}
	// A QEMU directory that does not exist: Start cannot run QEMU.
	failing := cfg
	failing.Dir = filepath.Join(e.run, harnessDir, "no-such-qemu")

	agenttest.RunMachineContract(t, agenttest.ContractConfig{
		New: func(t *testing.T) agent.Machine {
			start := time.Now()
			t.Cleanup(func() {
				if took := time.Since(start); t.Failed() || took > slowCase {
					t.Logf("case took %v", took.Round(time.Millisecond))
					showTails(t, cfg.ErrorLog, cfg.SerialLog)
				}
			})
			return qemu.New(cfg)
		},
		NewFailing: func(*testing.T) agent.Machine { return qemu.New(failing) },
		Crash:      func(t *testing.T, _ agent.Machine) { killChildQEMU(t) },
		UserKey:    userKey,
		HostKey:    hostKey,
		Timeout:    contractTimeout,
	})
}

// guestKeys returns the user's key, which app.Service.Create generated in
// the run's SSH directory, and the guest's host key recorded in knownHosts.
func guestKeys(t *testing.T, e *environment, knownHosts string) (ssh.Signer, ssh.PublicKey) {
	t.Helper()
	private, err := os.ReadFile(filepath.Join(e.store.SSHDir(), "id_ed25519"))
	if err != nil {
		t.Fatal(err)
	}
	userKey, err := ssh.ParsePrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	known, err := os.ReadFile(knownHosts)
	if err != nil {
		t.Fatal(err)
	}
	hostKey, _, _, _, err := ssh.ParseAuthorizedKey(known)
	if err != nil {
		t.Fatalf("recorded host key %s: %v", knownHosts, err)
	}
	return userKey, hostKey
}

// killChildQEMU kills the QEMU process of the running machine. qemu.Machine
// exposes no process ID, so the process is found in a process snapshot: in
// this test, the machine runs in the test process, and its QEMU is the only
// qemu-system-x86_64.exe whose parent is the test process (the QEMU of
// virtual machines run by agents are children of the agents).
func killChildQEMU(t *testing.T) {
	t.Helper()
	children, err := childrenNamed(qemuExe)
	if err != nil {
		t.Fatal(err)
	}
	if len(children) != 1 {
		t.Fatalf("found %v as QEMU processes of the test process, want exactly one", children)
	}
	if err := terminate(children[0].pid); err != nil {
		t.Fatal(err)
	}
	t.Logf("killed %v", children[0])
}

// Make sure the contract leaves no QEMU behind before the next test: every
// case stops its machine, and a failed start leaves no process.
func TestMachineContractLeavesNoQEMU(t *testing.T) {
	if envVal == nil {
		t.Skip("no virtual machine has run")
	}
	var children []process
	var err error
	if !poll(settleTimeout, func() bool {
		children, err = childrenNamed(qemuExe)
		return err == nil && len(children) == 0
	}) {
		t.Fatalf("QEMU processes left by the contract: %v (%v)", children, err)
	}
}
