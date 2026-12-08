package cli

import (
	"testing"

	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/vm"
)

func TestRunSpeaksTheUsersLanguage(t *testing.T) {
	t.Parallel()
	s := newStdio(t)
	env := testEnv(s, []string{"-x"}, s.in, s.out)
	env.Localizer = l10n.New("zh-CN")
	if code := Run(t.Context(), env); code != vm.ExitCagoError {
		t.Errorf("Run(-x) = %d, want %d", code, vm.ExitCagoError)
	}
	if got, want := read(t, s.err), "cago: 未知选项 -x\n运行 'cago --help' 查看用法。\n"; got != want {
		t.Errorf("stderr = %q, want %q", got, want)
	}
}

func TestRunReportsBootProgressInTheUsersLanguage(t *testing.T) {
	t.Parallel()
	s := newStdio(t)
	rec := &recorder{}
	env := testEnv(s, []string{"-d", "work", "--", "true"})
	env.Localizer = l10n.New("zh-CN")
	run(t.Context(), env, rec.sessions())
	rec.opts.Progress(vm.Progress{Stage: vm.StageWaitingForSSH})
	if got, want := read(t, s.err), "cago: 正在启动 work：正在等待虚拟机启动\n"; got != want {
		t.Errorf("stderr = %q, want %q", got, want)
	}
}
