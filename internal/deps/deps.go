//go:build deps

// Package deps pins third-party packages that are about to be used, so that
// go.mod and go.sum are complete before parallel work starts. It is never
// compiled into Cago. Remove an import once a real package imports it.
package deps

import (
	_ "github.com/Microsoft/go-winio"
	_ "github.com/containers/gvisor-tap-vsock/pkg/types"
	_ "github.com/containers/gvisor-tap-vsock/pkg/virtualnetwork"
	_ "github.com/goccy/go-yaml"
	_ "github.com/kdomanski/iso9660"
	_ "github.com/pkg/sftp"
	_ "golang.org/x/crypto/ssh"
	_ "golang.org/x/sys/windows"
	_ "golang.org/x/term"
	_ "gvisor.dev/gvisor/pkg/tcpip"
	_ "gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	_ "gvisor.dev/gvisor/pkg/tcpip/link/channel"
	_ "gvisor.dev/gvisor/pkg/tcpip/network/arp"
	_ "gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	_ "gvisor.dev/gvisor/pkg/tcpip/stack"
	_ "gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	_ "gvisor.dev/gvisor/pkg/tcpip/transport/udp"
)
