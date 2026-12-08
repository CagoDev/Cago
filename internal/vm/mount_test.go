package vm_test

import (
	"testing"

	"github.com/CagoDev/cago/internal/vm"
)

type containingMountCase struct {
	name      string
	mounted   []string
	dir       string
	wantRoot  string
	wantGuest string
	wantOK    bool
}

func runContainingMountCases(t *testing.T, tests []containingMountCase) {
	t.Helper()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			root, guest, ok := vm.ContainingMount(tt.mounted, tt.dir)
			if root != tt.wantRoot || guest != tt.wantGuest || ok != tt.wantOK {
				t.Errorf("ContainingMount(%q, %q) = (%q, %q, %v), want (%q, %q, %v)",
					tt.mounted, tt.dir, root, guest, ok, tt.wantRoot, tt.wantGuest, tt.wantOK)
			}
		})
	}
}

func TestContainingMount(t *testing.T) {
	t.Parallel()
	mounted := []string{`E:\Project`, `C:\Users\alice`}
	runContainingMountCases(t, []containingMountCase{
		{"same directory", mounted, `E:\Project`, `E:\Project`, "/mnt/e/Project", true},
		{"subdirectory", mounted, `E:\Project\Cago_dev\internal`, `E:\Project`, "/mnt/e/Project/Cago_dev/internal", true},
		// The guest directory must exist: the mounted part keeps the case of
		// the existing mount, the remainder keeps the case of dir.
		{"different case", mounted, `e:\project\X`, `E:\Project`, "/mnt/e/Project/X", true},
		{"different case, same directory", mounted, `e:\PROJECT`, `E:\Project`, "/mnt/e/Project", true},
		{"forward slashes and trailing separator", mounted, `C:/Users/Alice/src/`, `C:\Users\alice`, "/mnt/c/Users/alice/src", true},
		{"long path prefix", mounted, `\\?\E:\Project\a`, `E:\Project`, "/mnt/e/Project/a", true},
		{"not mounted", mounted, `D:\Project`, "", "", false},
		{"parent of a mount", mounted, `E:\`, "", "", false},
		{"sibling sharing a name prefix", mounted, `E:\Projects`, "", "", false},
		{"sibling sharing a name prefix, nested", mounted, `C:\Users\alice2\src`, "", "", false},
		{"UNC directory", mounted, `\\server\share`, "", "", false},
		{"relative directory", mounted, `Project`, "", "", false},
	})
}

func TestContainingMountEdgeCases(t *testing.T) {
	t.Parallel()
	runContainingMountCases(t, []containingMountCase{
		{"nil list", nil, `E:\Project`, "", "", false},
		{"empty list", []string{}, `E:\Project`, "", "", false},
		{"relative entry ignored", []string{`Project`}, `E:\Project`, "", "", false},
		{"dot entry ignored", []string{`E:\Project\..`, `E:\.`}, `E:\Project`, "", "", false},
		{"invalid entry skipped", []string{`E:\.`, `E:\Project`}, `E:\Project\a`, `E:\Project`, "/mnt/e/Project/a", true},
		{"entries differing only in case: first wins", []string{`E:\project`, `E:\Project`}, `E:\PROJECT\a`, `E:\project`, "/mnt/e/project/a", true},
	})
}

func TestContainingMountDriveRootAndNesting(t *testing.T) {
	t.Parallel()
	mounted := []string{`\\server\share`, `D:\`, `D:\work\repo`, `D:\work`}
	runContainingMountCases(t, []containingMountCase{
		{"drive root", mounted, `D:\`, `D:\`, "/mnt/d", true},
		{"under drive root", mounted, `D:\other`, `D:\`, "/mnt/d/other", true},
		{"exact nested mount", mounted, `D:\work`, `D:\work`, "/mnt/d/work", true},
		{"deepest mount wins", mounted, `D:\work\repo\src`, `D:\work\repo`, "/mnt/d/work/repo/src", true},
		{"deepest mount wins, different case", mounted, `d:\WORK\Repo\Src`, `D:\work\repo`, "/mnt/d/work/repo/Src", true},
	})
}
