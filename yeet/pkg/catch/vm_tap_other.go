// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build !linux

package catch

import (
	"errors"
	"net"
	"os"
)

func openQEMUTap(string) (*os.File, error) { return nil, errors.New("VM networking requires Linux") }

func qemuPeer(net.Conn, uint32) bool { return false }
