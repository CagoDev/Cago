//go:build deps

// Package deps pins third-party packages that are about to be used, so that
// go.mod and go.sum are complete before parallel work starts. It is never
// compiled into Cago. Remove an import once a real package imports it.
package deps

import (
	_ "charm.land/bubbles/v2/help"
	_ "charm.land/bubbles/v2/key"
	_ "charm.land/bubbles/v2/spinner"
	_ "charm.land/bubbles/v2/textinput"
	_ "charm.land/bubbletea/v2"
	_ "charm.land/lipgloss/v2"
	_ "github.com/muesli/cancelreader"
)
