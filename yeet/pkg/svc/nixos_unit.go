// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package svc

import (
	"fmt"
	"strings"
)

// NixSandboxLauncher is set by the NixOS package.
var NixSandboxLauncher string

// SandboxEtcMount describes a host file in the sandbox's fixed runtime.
type SandboxEtcMount struct {
	Path     string
	Optional bool
}

func (m SandboxEtcMount) BindFlag() string {
	if m.Optional {
		return "--ro-bind-try"
	}
	return "--ro-bind"
}

// SandboxEtcMounts returns the fixed files in their generation order.
// Older hosts emitted only the entries present when the unit was saved.
func SandboxEtcMounts() []SandboxEtcMount {
	return []SandboxEtcMount{
		{"/etc/ld.so.cache", true}, {"/etc/ld.so.conf", true}, {"/etc/ld.so.conf.d", true},
		{"/etc/nsswitch.conf", false}, {"/etc/passwd", false}, {"/etc/group", false},
		{"/etc/hosts", false}, {"/etc/localtime", false}, {"/etc/timezone", true},
		{"/etc/os-release", false}, {"/etc/ssl/certs", false}, {"/etc/ssl/openssl.cnf", true},
		{"/etc/ca-certificates.conf", true},
	}
}

const oldRuntime = "--ro-bind /usr /usr --ro-bind /bin /bin --ro-bind /sbin /sbin --ro-bind /lib /lib --ro-bind /lib64 /lib64 "
const nixRuntime = "--ro-bind /etc/yeet-os/sandbox-bin /bin --ro-bind /etc/yeet-os/sandbox-bin /usr/bin --ro-bind /etc/yeet-os/sandbox-lib /lib --ro-bind /etc/yeet-os/sandbox-lib /lib64 "
const zoneMount = "--ro-bind /etc/zoneinfo /usr/share/zoneinfo "
const nixEnvironment = "--setenv PATH /usr/bin:/bin --setenv LD_LIBRARY_PATH /lib "

// AdaptHostUnit projects the fixed host runtime in a saved generation onto
// this OS. Never search the payload arguments or discretionary mounts.
func AdaptHostUnit(raw string) (string, error) {
	if NixSandboxLauncher == "" {
		return raw, nil
	}
	lines := strings.Split(raw, "\n")
	for i, line := range lines {
		cmd, legacy := strings.CutPrefix(line, "ExecStart=/usr/bin/bwrap ")
		if !legacy {
			var ok bool
			cmd, ok = strings.CutPrefix(line, "ExecStart="+NixSandboxLauncher+" ")
			if !ok {
				continue
			}
		}
		if !legacy && !strings.Contains(cmd, " --die-with-parent "+nixRuntime) {
			continue
		}
		adapted, err := projectSandboxRuntime(cmd, legacy)
		if err != nil {
			return "", err
		}
		lines[i] = adapted
	}
	return strings.Join(lines, "\n"), nil
}

func projectSandboxRuntime(cmd string, legacy bool) (string, error) {
	if _, _, ok := strings.Cut(cmd, " -- "); !ok {
		return "", fmt.Errorf("sandbox unit is missing its payload")
	}
	prefix, rest, ok := strings.Cut(cmd, " --die-with-parent ")
	if !ok {
		return "", fmt.Errorf("unsupported bubblewrap runtime prefix")
	}
	if legacy {
		rest, ok = strings.CutPrefix(rest, oldRuntime)
	} else {
		rest, ok = strings.CutPrefix(rest, nixRuntime)
		if ok {
			rest = strings.TrimPrefix(rest, zoneMount)
			rest, ok = strings.CutPrefix(rest, nixEnvironment)
		}
	}
	if !ok {
		return "", fmt.Errorf("unsupported legacy bubblewrap runtime mount layout")
	}
	// Older generators omitted fixed files absent on their build host.
	// Consume only ordered, read-only identity mappings in this block.
	var fixed strings.Builder
	for _, mount := range SandboxEtcMounts() {
		binding := mount.Path + " " + mount.Path + " "
		if next, found := strings.CutPrefix(rest, "--ro-bind "+binding); found {
			rest = next
		} else {
			rest = strings.TrimPrefix(rest, "--ro-bind-try "+binding)
		}
		fixed.WriteString(mount.BindFlag() + " " + binding)
	}
	return "ExecStart=" + NixSandboxLauncher + " " + prefix + " --die-with-parent " + nixRuntime + zoneMount + nixEnvironment + fixed.String() + rest, nil
}
