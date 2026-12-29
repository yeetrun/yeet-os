// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build !linux

package dnet

import (
	"errors"
	"net"
)

type leasePeer struct{ pid int }

func identifyPeer(_ *net.UnixConn) (leasePeer, error) {
	return leasePeer{}, errors.New("requires Linux")
}
func (p leasePeer) alive() bool { return false }
func (p leasePeer) close()      {}
