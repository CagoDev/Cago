package archtest

// This file mirrors docs/design/code-structure.md §3.2 and §3.3. Changing a
// rule requires changing both the document and this file.

// rule is one row of the dependency table (§3.2). Package paths are relative
// to the module root and use forward slashes.
type rule struct {
	// deps lists the project packages the package may import.
	deps []string
	// testDeps lists project packages that only _test.go files may import,
	// in addition to deps.
	testDeps []string
	// any allows importing every project package.
	any bool
	// stdlibOnly forbids third-party imports other than those in
	// thirdParty.
	stdlibOnly bool
	// thirdParty lists the third-party import paths a stdlibOnly package
	// may import nonetheless.
	thirdParty []string
	// only restricts, per imported project package, which exported
	// identifiers may be used.
	only map[string][]string
}

// l10n is the localization package. Every package except archtest may
// import it, so that messages are declared where they arise (§3.2).
const l10n = "internal/l10n"

// goI18n is the go-i18n package in which messages are declared. The message
// extractor (goi18n extract) only finds messages declared with it directly.
const goI18n = "github.com/nicksnyder/go-i18n/v2/i18n"

var adapterDeps = []string{"internal/vm", l10n}

// depRules is the dependency table of §3.2. A package (directory) in the
// repository that has no row here is a violation.
var depRules = map[string]rule{
	"internal/vm":   {deps: []string{l10n}, stdlibOnly: true, thirdParty: []string{goI18n}},
	"internal/l10n": {},

	"internal/store":    {deps: adapterDeps},
	"internal/image":    {deps: adapterDeps},
	"internal/seed":     {deps: adapterDeps},
	"internal/netstack": {deps: adapterDeps},
	"internal/guestssh": {deps: adapterDeps},
	"internal/mount":    {deps: adapterDeps},
	"internal/platform": {deps: adapterDeps},

	"internal/qemu": {deps: []string{"internal/vm", l10n, "internal/netstack", "internal/platform"}},
	"internal/api":  {deps: []string{"internal/vm", l10n}},
	"internal/agent": {deps: []string{
		"internal/vm", l10n, "internal/api", "internal/qemu", "internal/mount", "internal/guestssh",
		"internal/store", "internal/platform",
	}, testDeps: []string{"internal/agent/agenttest"}}, // tests use the VM stand-in
	"internal/agent/agenttest": {deps: []string{"internal/vm", l10n, "internal/agent"},
		// Tests drive the real mount and SSH client code against the stand-in.
		testDeps: []string{"internal/mount", "internal/guestssh"}},
	"internal/app": {deps: []string{
		"internal/vm", l10n, "internal/api", "internal/store", "internal/image", "internal/seed",
		"internal/qemu", "internal/guestssh", "internal/platform",
	}, only: map[string][]string{"internal/qemu": {"CreateDisk"}},
		// Use-case tests run the real agent in-process against the VM stand-in.
		testDeps: []string{"internal/agent", "internal/agent/agenttest"}},
	"internal/tui": {deps: []string{"internal/vm", l10n, "internal/app"}},
	"internal/cli": {deps: []string{"internal/vm", l10n, "internal/app", "internal/tui"}},

	"cmd/cago":            {any: true},
	"internal/systemtest": {any: true},
	"e2e":                 {any: true},

	// Test-only package listed in §2; it imports no project packages.
	"internal/archtest": {},
}

// callRule is one row of the forbidden-call table (§3.3).
type callRule struct {
	// names are the forbidden package-level identifiers (functions, types,
	// variables) as "importpath.Name". Any reference counts, not only calls.
	names []string
	// testsOnly limits the rule to _test.go files.
	testsOnly bool
	// allowedIn lists package subtrees where the functions may be used.
	allowedIn []string
	// allowedInE2EFiles allows the names in end-to-end test files outside
	// e2e/, i.e. files whose build constraint requires the e2e tag.
	allowedInE2EFiles bool
	// allowedInProductionOf lists package subtrees whose non-test files may
	// use the functions.
	allowedInProductionOf []string
	// reason is appended to the violation message.
	reason string
}

var callRules = []callRule{
	{
		names: []string{
			goI18n + ".NewBundle", goI18n + ".Bundle", goI18n + ".NewLocalizer", goI18n + ".Localizer",
			goI18n + ".LocalizeConfig",
		},
		allowedIn: []string{l10n},
		reason:    "is only allowed in internal/l10n; declare an i18n.Message and translate it with l10n",
	},
	{
		names: []string{
			"os.Getenv", "os.LookupEnv", "os.Environ", "os.ExpandEnv", "syscall.Getenv", "syscall.Environ",
			"os.UserHomeDir", "os.UserCacheDir", "os.UserConfigDir",
		},
		allowedIn: []string{"cmd/cago", "e2e"},
		reason:    "is only allowed in cmd/cago; pass environment values as parameters",
	},
	{
		names:     []string{"time.Sleep"},
		testsOnly: true,
		reason:    "is forbidden in tests; use testing/synctest (synctest.Sleep / synctest.Wait) or wait on an event",
	},
	{
		names: []string{
			"os.Setenv", "os.Unsetenv", "os.Clearenv", "syscall.Setenv", "syscall.Unsetenv",
			"os.CreateTemp", "io/ioutil.TempDir", "io/ioutil.TempFile",
		},
		testsOnly: true,
		reason:    "is forbidden in tests; use t.TempDir() and parameters",
	},
	{
		names:     []string{"os.MkdirTemp"},
		testsOnly: true,
		// The e2e per-run data directory lives outside t.TempDir() so that
		// -e2e.keep can preserve it (code-structure.md §6.6.4).
		allowedIn:         []string{"e2e"},
		allowedInE2EFiles: true,
		reason:            "is forbidden in tests; use t.TempDir()",
	},
	{
		names: []string{
			"net.Listen", "net.ListenTCP", "net.ListenUDP", "net.ListenIP", "net.ListenPacket",
			"net.ListenUnix", "net.ListenUnixgram",
			"net.Dial", "net.DialTimeout", "net.DialTCP", "net.DialUDP", "net.DialIP", "net.DialUnix",
			"net.Dialer", "net.ListenConfig",
			"net/http.ListenAndServe", "net/http.ListenAndServeTLS",
			"net/http.Get", "net/http.Head", "net/http.Post", "net/http.PostForm", "net/http.DefaultClient",
			"net/http/httptest.NewServer", "net/http/httptest.NewTLSServer", "net/http/httptest.NewUnstartedServer",
		},
		allowedIn:         []string{"e2e"},
		allowedInE2EFiles: true,
		// QEMU's -netdev stream listener on 127.0.0.1 (architecture.md §4.3).
		allowedInProductionOf: []string{"internal/qemu"},
		reason:                "is forbidden outside e2e tests; use net.Pipe or in-memory connections",
	},
}
