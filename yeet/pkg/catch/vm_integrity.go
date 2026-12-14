// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"

	"github.com/yeetrun/yeet/pkg/db"
	"golang.org/x/sys/unix"
)

func isVMJailerUpgradeService(service *db.Service) bool {
	return service != nil && service.ServiceType == db.ServiceTypeVM && service.VM != nil && strings.TrimSpace(service.Name) != ""
}

type vmJailerFileIdentity struct {
	dev uint64
	ino uint64
}

func vmJailerFileIdentityForFile(file *os.File) (vmJailerFileIdentity, unix.Stat_t, error) {
	var stat unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &stat); err != nil {
		return vmJailerFileIdentity{}, unix.Stat_t{}, fmt.Errorf("inspect VM jailer file descriptor: %w", err)
	}
	return vmJailerFileIdentity{dev: uint64(stat.Dev), ino: uint64(stat.Ino)}, stat, nil
}

func vmJailerNameIdentityAt(dir *os.File, name string) (vmJailerFileIdentity, unix.Stat_t, error) {
	var stat unix.Stat_t
	if err := unix.Fstatat(int(dir.Fd()), name, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return vmJailerFileIdentity{}, unix.Stat_t{}, err
	}
	return vmJailerFileIdentity{dev: uint64(stat.Dev), ino: uint64(stat.Ino)}, stat, nil
}

func closeVMJailerFileOnError(file *os.File, cause error) error {
	if err := file.Close(); err != nil {
		return errors.Join(cause, fmt.Errorf("close VM jailer file descriptor: %w", err))
	}
	return cause
}

var vmRuntimeEnsureLocks sync.Map

func publishVMRuntimeCacheNoReplace(parent, staging, final string) error {
	parentDir, err := os.Open(parent)
	if err != nil {
		return fmt.Errorf("open VM runtime cache parent: %w", err)
	}
	defer func() { _ = parentDir.Close() }()
	return renameVMJailerUnitNameNoReplaceAt(
		int(parentDir.Fd()), filepath.Base(staging),
		int(parentDir.Fd()), filepath.Base(final),
	)
}

func ensureTrustedVMRuntimeCacheTree(root string, components ...string) (string, error) {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", fmt.Errorf("create VM runtime cache root: %w", err)
	}
	if err := validateTrustedVMRuntimeCachePath(root, true); err != nil {
		return "", err
	}
	current := root
	for _, component := range components {
		child, err := ensureTrustedVMRuntimeCacheChild(current, component)
		if err != nil {
			return "", err
		}
		current = child
	}
	return current, nil
}

func ensureTrustedVMRuntimeCacheChild(parent, component string) (string, error) {
	if component == "" || filepath.Base(component) != component || component == "." || component == ".." {
		return "", fmt.Errorf("invalid VM runtime cache path component %q", component)
	}
	child := filepath.Join(parent, component)
	if err := os.Mkdir(child, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return "", fmt.Errorf("create VM runtime cache directory %s: %w", child, err)
	}
	if err := validateTrustedVMRuntimeCachePath(child, true); err != nil {
		return "", err
	}
	return child, nil
}

func validateTrustedVMRuntimeCachePath(path string, directory bool) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspect VM runtime cache path %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("VM runtime cache path %s is a symbolic link", path)
	}
	if err := validateVMRuntimeCachePathType(path, info, directory); err != nil {
		return err
	}
	if info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("VM runtime cache path %s is group or other writable", path)
	}
	return validateVMRuntimeCachePathOwner(path, info)
}

func validateVMRuntimeCachePathType(path string, info os.FileInfo, directory bool) error {
	if directory && !info.IsDir() {
		return fmt.Errorf("VM runtime cache path %s must be a directory", path)
	}
	if !directory && !info.Mode().IsRegular() {
		return fmt.Errorf("VM runtime cache path %s must be a regular file", path)
	}
	return nil
}

func validateVMRuntimeCachePathOwner(path string, info os.FileInfo) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("inspect VM runtime cache owner %s", path)
	}
	uid := uint32(os.Geteuid())
	if stat.Uid != 0 && stat.Uid != uid {
		return fmt.Errorf("VM runtime cache path %s is owned by UID %d, want %d", path, stat.Uid, uid)
	}
	return nil
}

func writeVMRuntimeCacheFile(path string, raw []byte, mode os.FileMode) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create VM runtime cache file: %w", err)
	}
	if _, err := file.Write(raw); err != nil {
		_ = file.Close()
		return fmt.Errorf("write VM runtime cache file: %w", err)
	}
	if err := file.Chmod(mode); err != nil {
		_ = file.Close()
		return fmt.Errorf("set VM runtime cache file permissions: %w", err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return fmt.Errorf("sync VM runtime cache file: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close VM runtime cache file: %w", err)
	}
	return nil
}

func syncVMRuntimeDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open VM runtime directory for sync: %w", err)
	}
	defer func() { _ = dir.Close() }()
	if err := dir.Sync(); err != nil {
		return fmt.Errorf("sync VM runtime directory: %w", err)
	}
	return nil
}

func vmRuntimeCacheLock(path string) *sync.Mutex {
	lock, _ := vmRuntimeEnsureLocks.LoadOrStore(path, &sync.Mutex{})
	return lock.(*sync.Mutex)
}

func vmRuntimeSHA256Bytes(raw []byte) string {
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

const (
	defaultVMRuntimeCatalogURL = "https://raw.githubusercontent.com/yeetrun/yeet-vm-images/main/runtime-catalog.json"
	maxVMRuntimeCatalogBytes   = 4 << 20
)

func decodeVMRuntimeJSONArray(raw []byte, label string) ([]json.RawMessage, error) {
	var values []json.RawMessage
	if err := json.Unmarshal(raw, &values); err != nil {
		return nil, fmt.Errorf("%s must be a JSON array: %w", label, err)
	}
	if values == nil {
		return nil, fmt.Errorf("%s must be a JSON array", label)
	}
	return values, nil
}

func trustedVMRuntimeHTTPClient(client *http.Client, requireTrustedURL bool) *http.Client {
	if client == nil {
		client = http.DefaultClient
	}
	if !requireTrustedURL {
		return client
	}
	trustedClient := *client
	previousPolicy := client.CheckRedirect
	trustedClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if err := validateTrustedVMRuntimeRedirect(req, via); err != nil {
			return err
		}
		if previousPolicy != nil {
			return previousPolicy(req, via)
		}
		return nil
	}
	return &trustedClient
}

func validateTrustedVMRuntimeRedirect(req *http.Request, via []*http.Request) error {
	if len(via) == 0 || len(via) >= 5 {
		return fmt.Errorf("reject VM runtime redirect chain")
	}
	if req.URL.Scheme != "https" || req.URL.User != nil || req.URL.Port() != "" || req.URL.Fragment != "" {
		return fmt.Errorf("reject untrusted VM runtime redirect to %s", req.URL.Redacted())
	}
	initialHost := via[0].URL.Hostname()
	targetHost := req.URL.Hostname()
	if trustedVMRuntimeRedirectHost(initialHost, targetHost, req.URL.String()) {
		return nil
	}
	return fmt.Errorf("reject untrusted VM runtime redirect from %s to %s", initialHost, targetHost)
}

func trustedVMRuntimeRedirectHost(initialHost, targetHost, rawURL string) bool {
	switch initialHost {
	case "raw.githubusercontent.com":
		return targetHost == initialHost && validateTrustedYeetVMArtifactURL(rawURL, "runtime redirect") == nil
	case "github.com":
		return targetHost == "release-assets.githubusercontent.com" ||
			targetHost == initialHost && validateTrustedYeetVMArtifactURL(rawURL, "runtime redirect") == nil
	default:
		return false
	}
}

func isLowerSHA256(value string) bool {
	if len(value) != 64 || value != strings.ToLower(value) {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

var (
	vmRuntimeSHA256Pattern   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	vmRuntimeCommitPattern   = regexp.MustCompile(`^[0-9a-f]{40}$`)
	vmRuntimeWorkflowPattern = regexp.MustCompile(`^[1-9][0-9]*$`)
)

func decodeStrictVMRuntimeJSON(raw []byte, target any, label string) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("decode %s: %w", label, err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		if err == nil {
			return fmt.Errorf("decode %s: multiple JSON values", label)
		}
		return fmt.Errorf("decode %s trailing data: %w", label, err)
	}
	return nil
}

func decodeVMRuntimeJSONObject(raw []byte, label string) (map[string]json.RawMessage, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return nil, fmt.Errorf("decode %s: %w", label, err)
	}
	if object == nil {
		return nil, fmt.Errorf("%s must be a JSON object", label)
	}
	return object, nil
}

func requireVMRuntimeJSONFields(object map[string]json.RawMessage, label string, fields ...string) error {
	for _, field := range fields {
		if _, ok := object[field]; !ok {
			return fmt.Errorf("%s missing required field %q", label, field)
		}
	}
	return nil
}

func quarantineAndDeleteVMRuntimePruneLeaf(parent *os.File, parentPath, name string) error {
	wantID, stat, err := vmJailerNameIdentityAt(parent, name)
	if err != nil {
		return err
	}
	if uint32(stat.Mode)&unix.S_IFMT != unix.S_IFDIR {
		return fmt.Errorf("VM runtime prune leaf is not a directory")
	}
	quarantineName, err := newVMRuntimePruneQuarantineName(name)
	if err != nil {
		return err
	}
	if err := renameVMJailerUnitNameNoReplaceAt(int(parent.Fd()), name, int(parent.Fd()), quarantineName); err != nil {
		return fmt.Errorf("quarantine VM runtime cache leaf: %w", err)
	}
	if err := parent.Sync(); err != nil {
		return fmt.Errorf("sync VM runtime quarantine: %w", err)
	}
	if err := validateVMRuntimePruneQuarantine(parent, quarantineName, wantID); err != nil {
		return err
	}
	if err := os.RemoveAll(filepath.Join(parentPath, quarantineName)); err != nil {
		return fmt.Errorf("remove quarantined VM runtime: %w", err)
	}
	if err := parent.Sync(); err != nil {
		return fmt.Errorf("sync VM runtime removal: %w", err)
	}
	return nil
}

func validateVMRuntimePruneQuarantine(parent *os.File, name string, wantID vmJailerFileIdentity) error {
	gotID, gotStat, err := vmJailerNameIdentityAt(parent, name)
	if err != nil || gotID != wantID || uint32(gotStat.Mode)&unix.S_IFMT != unix.S_IFDIR {
		return errors.Join(fmt.Errorf("VM runtime quarantine identity changed"), err)
	}
	return nil
}

func newVMRuntimePruneQuarantineName(name string) (string, error) {
	var random [12]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", fmt.Errorf("generate VM runtime prune quarantine name: %w", err)
	}
	return "." + name + ".prune-" + hex.EncodeToString(random[:]), nil
}

func vmKernelComponentConfigured(kernel db.VMKernelArtifactConfig) bool {
	return strings.TrimSpace(kernel.ID) != "" || strings.TrimSpace(kernel.ManifestSHA256) != "" ||
		strings.TrimSpace(kernel.SHA256) != "" || strings.TrimSpace(kernel.Path) != "" || strings.TrimSpace(kernel.Source) != ""
}
