//go:build e2e && windows

package e2e

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// stillActive is the exit code GetExitCodeProcess reports for a process
// that has not exited (STILL_ACTIVE); golang.org/x/sys/windows does not
// define it.
const stillActive = 259

// maxJobProcesses bounds the process list read from the job. The harness
// expects a handful of processes; more is reported as an error.
const maxJobProcesses = 1024

// jobProcessIDList is JOBOBJECT_BASIC_PROCESS_ID_LIST with room for
// maxJobProcesses entries.
type jobProcessIDList struct {
	NumberOfAssignedProcesses uint32
	NumberOfProcessIdsInList  uint32
	ProcessIdList             [maxJobProcesses]uintptr
}

// jobProcessIDs returns the IDs of the processes in the job that the test
// process belongs to directly: the kill-on-close job of TestMain. Processes
// in jobs nested inside it (such as the agents' own jobs) are members of it
// too. A NULL job handle names the immediate job of the calling process.
func jobProcessIDs() ([]uint32, error) {
	list := new(jobProcessIDList)
	err := windows.QueryInformationJobObject(0, windows.JobObjectBasicProcessIdList,
		uintptr(unsafe.Pointer(list)), uint32(unsafe.Sizeof(*list)), nil)
	if err != nil {
		return nil, fmt.Errorf("query the processes of the job: %w", err)
	}
	if list.NumberOfProcessIdsInList < list.NumberOfAssignedProcesses {
		return nil, fmt.Errorf("the job holds %d processes, more than %d", list.NumberOfAssignedProcesses, maxJobProcesses)
	}
	ids := make([]uint32, list.NumberOfProcessIdsInList)
	for i := range ids {
		ids[i] = uint32(list.ProcessIdList[i])
	}
	return ids, nil
}

// process is an entry of a process snapshot.
type process struct {
	pid, parent uint32
	exe         string // file name of the executable, without directory
}

func (p process) String() string {
	return fmt.Sprintf("%s (PID %d, parent %d)", p.exe, p.pid, p.parent)
}

// processes returns a snapshot of every process of the system
// (CreateToolhelp32Snapshot).
func processes() ([]process, error) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, fmt.Errorf("process snapshot: %w", err)
	}
	defer windows.CloseHandle(snap)
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	var list []process
	err = windows.Process32First(snap, &entry)
	for err == nil {
		list = append(list, process{
			pid:    entry.ProcessID,
			parent: entry.ParentProcessID,
			exe:    windows.UTF16ToString(entry.ExeFile[:]),
		})
		err = windows.Process32Next(snap, &entry)
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return nil, fmt.Errorf("process snapshot: %w", err)
	}
	return list, nil
}

// processImage returns the full path of the executable of the process pid.
func processImage(pid uint32) (string, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &n); err != nil {
		return "", err
	}
	return windows.UTF16ToString(buf[:n]), nil
}

// processStart returns the creation time of the running process pid, in
// 100-nanosecond intervals since 1601, or an error if no such process
// runs.
func processStart(pid uint32) (int64, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return 0, err
	}
	if code != stillActive {
		return 0, fmt.Errorf("process %d has exited", pid)
	}
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &created, &exited, &kernel, &user); err != nil {
		return 0, err
	}
	return int64(created.HighDateTime)<<32 | int64(created.LowDateTime), nil
}

// processRunning reports whether the process pid runs.
func processRunning(pid uint32) bool {
	_, err := processStart(pid)
	return err == nil
}

// terminate kills the process pid.
func terminate(pid uint32) error {
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		return fmt.Errorf("open process %d: %w", pid, err)
	}
	defer windows.CloseHandle(h)
	if err := windows.TerminateProcess(h, 1); err != nil {
		return fmt.Errorf("terminate process %d: %w", pid, err)
	}
	return nil
}

// childrenNamed returns the running processes called exe (compared without
// regard to case) whose parent is the test process.
func childrenNamed(exe string) ([]process, error) {
	all, err := processes()
	if err != nil {
		return nil, err
	}
	self := uint32(os.Getpid())
	var found []process
	for _, p := range all {
		if p.parent == self && strings.EqualFold(p.exe, exe) {
			found = append(found, p)
		}
	}
	return found, nil
}

// leftovers returns the processes, other than the test process, that are
// in the job of the test process or run an executable under dir. The
// second criterion does not depend on how nested jobs report their
// members: every executable that the harness starts (cago.exe, QEMU) lies
// under the run directory.
func leftovers(dir string) ([]process, error) {
	ids, err := jobProcessIDs()
	if err != nil {
		return nil, err
	}
	all, err := processes()
	if err != nil {
		return nil, err
	}
	self := uint32(os.Getpid())
	inJob := make(map[uint32]bool, len(ids))
	for _, id := range ids {
		inJob[id] = true
	}
	prefix := strings.ToLower(strings.TrimRight(dir, `\`) + `\`)
	var found []process
	seen := make(map[uint32]bool)
	for _, p := range all {
		if p.pid == self || p.pid == 0 {
			continue
		}
		hit := inJob[p.pid]
		if !hit {
			if path, err := processImage(p.pid); err == nil && strings.HasPrefix(strings.ToLower(path), prefix) {
				hit = true
			}
		}
		if hit {
			found = append(found, p)
			seen[p.pid] = true
		}
	}
	// A job member that has exited between the two queries is not listed;
	// one missing from the snapshot for another reason still is.
	for _, id := range ids {
		if id != self && !seen[id] && processRunning(id) {
			found = append(found, process{pid: id, exe: "?"})
		}
	}
	return found, nil
}
