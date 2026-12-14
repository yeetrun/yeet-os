// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/yeetrun/yeet/pkg/db"
)

// Yeet OS imports pools without mounting unrelated filesystems. Custom VM
// roots can live outside the services tree. Read inventory before opening
// the store, including when a pending restore fences database writers.
func mountVMRoots(ctx context.Context, dataDir string) error {
	raw, err := os.ReadFile(filepath.Join(dataDir, "db.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var inventory machineInventory
	if err := json.Unmarshal(raw, &inventory); err != nil {
		return err
	}
	names := inventory.zfsVMNames()
	if len(names) > 0 && inventory.DataVersion != db.CurrentDataVersion {
		return errors.New("cannot mount VM roots from incompatible database")
	}
	var failures []error
	for _, name := range names {
		svc := inventory.Services[name]
		if err := mountVMRoot(ctx, svc.ServiceRootZFS, svc.ServiceRoot); err != nil {
			failures = append(failures, fmt.Errorf("mount VM %q: %w", name, err))
		}
	}
	return errors.Join(failures...)
}

// Parents must precede children, regardless of service name.
func (inventory machineInventory) zfsVMNames() []string {
	var names []string
	for name, svc := range inventory.Services {
		if svc.VM != nil && svc.ServiceRootZFS != "" {
			names = append(names, name)
		}
	}
	slices.SortFunc(names, func(a, b string) int {
		return strings.Compare(inventory.Services[a].ServiceRoot, inventory.Services[b].ServiceRoot)
	})
	return names
}

func mountVMRoot(ctx context.Context, dataset, root string) error {
	if err := validateZFSName("service dataset", dataset, true); err != nil {
		return err
	}
	if strings.HasPrefix(dataset, "-") || !filepath.IsAbs(root) || filepath.Clean(root) != root || root == "/" {
		return fmt.Errorf("invalid VM mount %q at %q", dataset, root)
	}
	if verifyVMRoot(ctx, dataset, root) == nil {
		return nil
	}
	if err := checkVMRootMountpoint(ctx, dataset, root); err != nil {
		return err
	}
	if _, stderr, err := runZFSCommand(ctx, "mount", dataset); err != nil {
		return formatZFSCommandError("zfs mount "+dataset, stderr, err)
	}
	return verifyVMRoot(ctx, dataset, root)
}

func checkVMRootMountpoint(ctx context.Context, dataset, root string) error {
	props, stderr, err := runZFSCommand(ctx, "list", "-H", "-t", "filesystem", "-o", "mountpoint,canmount,mounted", dataset)
	if err != nil {
		return formatZFSCommandError("zfs list "+dataset, stderr, err)
	}
	if strings.TrimSuffix(props, "\n") != root+"\ton\tno" {
		return fmt.Errorf("dataset %q cannot be mounted at %q (got %q)", dataset, root, props)
	}
	entries, err := os.ReadDir(root)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if len(entries) != 0 {
		return fmt.Errorf("refusing to mount over nonempty VM root %q", root)
	}
	return nil
}

// Check again at launch so a failed or subsequently lost mount can never
// redirect writes to the underlying host filesystem.
func verifyVMRoot(ctx context.Context, dataset, root string) error {
	if dataset == "" {
		return nil
	}
	if err := exec.CommandContext(ctx, "findmnt", "-rn", "-t", "zfs", "-S", dataset, "-M", root).Run(); err != nil {
		return fmt.Errorf("expected VM dataset %q mounted at %q: %w", dataset, root, err)
	}
	return nil
}
