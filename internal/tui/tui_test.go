package tui

import (
	"context"
	"os"
	"testing"

	"github.com/CagoDev/cago/internal/app"
	"github.com/CagoDev/cago/internal/l10n"
)

func TestRunRejectsIncompleteOptions(t *testing.T) {
	t.Parallel()
	svc := &app.Service{}
	newTerminal := func() *app.Terminal { return nil }
	loc := l10n.New()
	tests := map[string]Options{
		"no service":   {In: os.Stdin, Out: os.Stdout, NewTerminal: newTerminal, Localizer: loc},
		"no input":     {Service: svc, Out: os.Stdout, NewTerminal: newTerminal, Localizer: loc},
		"no output":    {Service: svc, In: os.Stdin, NewTerminal: newTerminal, Localizer: loc},
		"no terminal":  {Service: svc, In: os.Stdin, Out: os.Stdout, Localizer: loc},
		"no localizer": {Service: svc, In: os.Stdin, Out: os.Stdout, NewTerminal: newTerminal},
	}
	for name, opts := range tests {
		if err := Run(context.Background(), opts); err == nil {
			t.Errorf("%s: Run succeeds", name)
		}
	}
}
