package qemu

import (
	"context"
	"fmt"
	"net"
)

// acceptFrom accepts connections on ln until one comes from the process
// pid, as told by peerPID, and returns it. Every other connection is closed
// at once, including those whose owner peerPID cannot tell: any local
// process can connect to a loopback port, and only QEMU may join the
// virtual machine's network. ln is closed when acceptFrom returns, also when
// ctx ends first, so no process can connect after QEMU.
//
// A local process that floods the port with connections can delay QEMU's
// own connection, up to the deadline of ctx (the start deadline), and so
// make the start fail. That is a denial of service only: the process cannot
// take QEMU's place.
func acceptFrom(ctx context.Context, ln net.Listener, pid int, peerPID func(net.Conn) (int, error)) (net.Conn, error) {
	defer ln.Close()
	stop := context.AfterFunc(ctx, func() { _ = ln.Close() })
	defer stop()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil, fmt.Errorf("accept on %s: %w", ln.Addr(), ctx.Err())
			}
			return nil, fmt.Errorf("accept on %s: %w", ln.Addr(), err)
		}
		if peer, err := peerPID(conn); err == nil && peer == pid {
			return conn, nil
		}
		_ = conn.Close()
	}
}
