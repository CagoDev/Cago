package tui

import (
	"context"
	"os"
	"testing"

	"github.com/CagoDev/cago/internal/app"
)

func TestRunRejectsIncompleteOptions(t *testing.T) {
	t.Parallel()
	svc := &app.Service{}
	newTerminal := func() *app.Terminal { return nil }
	tests := map[string]Options{
		"no service":  {In: os.Stdin, Out: os.Stdout, NewTerminal: newTerminal},
		"no input":    {Service: svc, Out: os.Stdout, NewTerminal: newTerminal},
		"no output":   {Service: svc, In: os.Stdin, NewTerminal: newTerminal},
		"no terminal": {Service: svc, In: os.Stdin, Out: os.Stdout},
	}
	for name, opts := range tests {
		if err := Run(context.Background(), opts); err == nil {
			t.Errorf("%s: Run succeeds", name)
		}
	}
}
