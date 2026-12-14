// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"context"
	"fmt"
	"io"
	"os"
)

// Lock order is install (startup only), VM operation, then resolver guard.
// Never wait for the VM operation while holding the resolver read lock.
func (s *Server) withMachineMutation(ctx context.Context, fn func() error) error {
	return s.withRestoreMutation(ctx, func() error {
		if err := checkVMJournals(s.cfg.RootDir); err != nil {
			return err
		}
		return fn()
	})
}

func (s *Server) withRestoreMutation(ctx context.Context, fn func() error) error {
	if err := s.checkTailscaleResolverMutationAllowed(); err != nil {
		return err
	}
	return withMachineOperation(ctx, s.cfg.RootDir, func() error {
		return s.withTailscaleResolverMutationGuard(fn)
	})
}

func lockMachineStartup(ctx context.Context, root string) (io.Closer, error) {
	return AcquireCatchInstallTransactionLock(ctx, root, uint32(os.Geteuid()))
}

func (s *Server) withStartupRestore(ctx context.Context, restore func() error) error {
	if err := s.checkTailscaleResolverMutationAllowed(); err != nil {
		return err
	}
	acquire := s.acquireCatchInstallLock
	if acquire == nil {
		acquire = lockMachineStartup
	}
	install, err := acquire(ctx, s.cfg.RootDir)
	if err != nil {
		return err
	}
	defer func() { _ = install.Close() }()
	return s.withRestoreMutation(ctx, func() error {
		paths, err := discoverTailscaleResolverJournals(s.cfg.RootDir)
		if err != nil {
			return err
		}
		if len(paths) > 0 {
			return fmt.Errorf("finish pending Tailscale resolver recovery before VM restore")
		}
		return restore()
	})
}
