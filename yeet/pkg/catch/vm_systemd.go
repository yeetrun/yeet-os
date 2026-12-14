// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yeetrun/yeet/pkg/db"
	"github.com/yeetrun/yeet/pkg/serviceid"
)

func systemdVMExecArguments(values []string) []string {
	escaped := make([]string, len(values))
	for i, value := range values {
		escaped[i] = systemdVMExecArgument(value)
	}
	return escaped
}

func systemdVMExecArgument(value string) string {
	return systemdVMUnitValue(value, true)
}

func systemdVMWorkingDirectory(value string) string {
	return systemdVMUnitValue(value, false)
}

func systemdVMUnitValue(value string, escapeDollar bool) string {
	needsQuotes := value == "" || strings.ContainsAny(value, " \a\b\t\r\n\v\f\"'\\")
	var escaped strings.Builder
	for _, char := range value {
		writeSystemdVMUnitRune(&escaped, char, escapeDollar)
	}
	if needsQuotes {
		return `"` + escaped.String() + `"`
	}
	return escaped.String()
}

func writeSystemdVMUnitRune(escaped *strings.Builder, char rune, escapeDollar bool) {
	if char == '$' {
		if escapeDollar {
			escaped.WriteString("$$")
		} else {
			escaped.WriteRune(char)
		}
		return
	}
	replacements := map[rune]string{
		'%': "%%", '\\': `\\`, '"': `\"`, '\a': `\a`, '\b': `\b`, '\n': `\n`,
		'\r': `\r`, '\t': `\t`, '\v': `\v`, '\f': `\f`,
	}
	if replacement, ok := replacements[char]; ok {
		escaped.WriteString(replacement)
		return
	}
	escaped.WriteRune(char)
}

func regenerateHostStorageVMSystemdUnit(ctx context.Context, cfg Config, service *db.Service, runner string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if service == nil || service.VM == nil {
		return nil, nil
	}
	unit, err := renderMachineUnit(cfg, service.Name, runner, serviceRootFromConfig(cfg, *service))
	if err != nil {
		return nil, err
	}
	path := filepath.Join(vmSystemdSystemDir, vmSystemdUnitName(service.Name))
	if err := writeVMSystemdUnitAtomic(path, []byte(unit), 0644); err != nil {
		return nil, err
	}
	return []string{filepath.Base(path)}, nil
}

// RenderRecoveryVMUnit rebuilds the launcher from portable machine identity.
func RenderRecoveryVMUnit(dataDir, servicesRoot string, service *db.Service) (string, error) {
	if service == nil || service.VM == nil || packagedRunner == "" {
		return "", fmt.Errorf("VM recovery requires a saved machine and packaged Catch")
	}
	cfg := Config{RootDir: dataDir, ServicesRoot: servicesRoot}
	return renderMachineUnit(cfg, service.Name, packagedRunner, serviceRootFromConfig(cfg, *service))
}

func writeVMSystemdUnitAtomic(path string, contents []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if _, err := tmp.Write(contents); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

func renderMachineUnit(cfg Config, name, runner, root string) (string, error) {
	if err := serviceid.Validate(name); err != nil {
		return "", err
	}
	for _, path := range []string{runner, root, cfg.RootDir, cfg.ServicesRoot} {
		if !filepath.IsAbs(path) || path != filepath.Clean(path) {
			return "", fmt.Errorf("invalid VM unit path %q", path)
		}
	}
	if packagedRunner != "" && runner == packagedRunner {
		runner = filepath.Join("/nix/var/nix/gcroots/yeet-vms", vmSystemdUnitName(name), "catch")
	}
	command := strings.Join(systemdVMExecArguments([]string{runner, "-data-dir", cfg.RootDir, "-services-root", cfg.ServicesRoot, "vm-boot", name, "--prepare-network"}), " ")
	return fmt.Sprintf(`[Unit]
Description=yeet VM %s
After=network-online.target yeet-ns.service
Wants=network-online.target
StartLimitIntervalSec=120
StartLimitBurst=3

[Service]
WorkingDirectory=%s
ExecStart=%s
Restart=on-failure
RestartForceExitStatus=75
RestartSec=2
KillMode=mixed
TimeoutStopSec=60
UMask=0077

[Install]
WantedBy=multi-user.target
`, name, systemdVMWorkingDirectory(root), command), nil
}

// Only the unit supervisor signals readiness. Network preparation must be
// complete before Catch treats a TAP as belonging to a running guest.
func notifyVMReady() error {
	path := os.Getenv("NOTIFY_SOCKET")
	if path == "" {
		return nil
	}
	conn, err := net.DialTimeout("unixgram", path, time.Second)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
		return err
	}
	_, err = conn.Write([]byte("READY=1"))
	return err
}
