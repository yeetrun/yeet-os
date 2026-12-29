// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package dnet

import (
	"fmt"
	"log"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/yeetrun/yeet/pkg/db"
	"golang.org/x/time/rate"
)

// ServeUDPLeases only accepts local streams from a managed, opted-in service.
// No address or network identifiers are supplied by the client.
func ServeUDPLeases(store *db.Store) {
	if runtime.GOOS != "linux" {
		return
	}
	ln, err := listenLeases(UDPLeaseDir)
	if err != nil {
		log.Printf("LAN UDP lease service disabled: %v", err)
		return
	}
	defer func() { _ = ln.Close() }()
	p := &plugin{db: store}
	p.acceptLeaseClients(ln)
}

func (p *plugin) acceptLeaseClients(ln *net.UnixListener) {
	limiter := rate.NewLimiter(8, 32)
	slots := make(chan struct{}, 256)
	for {
		c, err := ln.AcceptUnix()
		if err != nil {
			log.Printf("LAN UDP lease service stopped: %v", err)
			return
		}
		if !limiter.Allow() {
			_ = c.Close()
			continue
		}
		select {
		case slots <- struct{}{}:
			go func() {
				defer func() { _ = c.Close(); <-slots }()
				p.serveLease(c)
			}()
		default:
			_ = c.Close()
		}
	}
}

func listenLeases(dir string) (*net.UnixListener, error) {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "lease.sock")
	return bindLeaseSocket(path)
}

func removeLeaseSocket(path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("refusing to remove non-socket")
	}
	if c, err := net.DialTimeout("unix", path, time.Second); err == nil {
		_ = c.Close()
		return fmt.Errorf("UDP lease broker already listening")
	}
	return os.Remove(path)
}

func bindLeaseSocket(path string) (*net.UnixListener, error) {
	if err := removeLeaseSocket(path); err != nil {
		return nil, err
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0666); err != nil {
		_ = ln.Close()
		return nil, err
	}
	return ln, nil
}

func parseLeaseRequest(c *net.UnixConn) uint16 {
	if c.SetReadDeadline(time.Now().Add(3*time.Second)) != nil {
		return 0
	}
	port, err := readLeasePort(c)
	if err != nil || c.SetReadDeadline(time.Time{}) != nil {
		return 0
	}
	return port
}

func (p *plugin) serveLease(c *net.UnixConn) {
	port := parseLeaseRequest(c)
	if port == 0 {
		return
	}
	peer, err := identifyPeer(c)
	if err != nil {
		return
	}
	defer peer.close()
	l, err := lookupLease(peer.pid, port, p.db)
	if err != nil {
		return
	}
	defer p.revokeLease(l)
	p.processLease(c, peer, l)
}

func (p *plugin) processLease(c *net.UnixConn, peer leasePeer, l *udpLease) {
	proc := fmt.Sprintf("/proc/%d", peer.pid)
	inode := ""
	serveLeaseStream(c, func() (netip.AddrPort, error) {
		socket := socketInode(proc, l.local)
		if socket == "" || (inode != "" && socket != inode) || !peer.alive() {
			return netip.AddrPort{}, fmt.Errorf("UDP socket has no active owner")
		}
		first := inode == ""
		inode = socket
		return p.renewLease(l, first)
	}, leaseHeartbeat)
}
