// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package dnet

import (
	"net"

	"golang.org/x/sys/unix"
)

type leasePeer struct{ pid, fd int }

func (p leasePeer) alive() bool { return unix.PidfdSendSignal(p.fd, 0, nil, 0) == nil }
func (p leasePeer) close()      { _ = unix.Close(p.fd) }

func identifyPeer(c *net.UnixConn) (leasePeer, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return leasePeer{}, err
	}
	var peerErr error
	peer := leasePeer{}
	err = raw.Control(func(fd uintptr) {
		cred, e := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		if e != nil {
			peerErr = e
			return
		}
		peer.pid = int(cred.Pid)
		// Bind the identity check to the original process even if its numeric
		// PID has since been recycled. Require Linux 6.5+ for this capability.
		peer.fd, peerErr = unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_PEERPIDFD)
	})
	if err != nil {
		return leasePeer{}, err
	}
	return peer, peerErr
}
