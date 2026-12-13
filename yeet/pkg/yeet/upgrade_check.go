// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package yeet

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/yeetrun/yeet/pkg/buildinfo"
)

type upgradeStatus string

const (
	upgradeStatusHostManaged     upgradeStatus = "host managed"
	upgradeStatusCurrent         upgradeStatus = "current"
	upgradeStatusUpdateAvailable upgradeStatus = "update available"
	upgradeStatusReinstall       upgradeStatus = "reinstall release"
	upgradeStatusAhead           upgradeStatus = "newer than target"
	upgradeStatusUnknown         upgradeStatus = "unknown"
	upgradeStatusUnreachable     upgradeStatus = "unreachable"
	upgradeStatusDev             upgradeStatus = "dev build"
)

type upgradeCheckRequest struct {
	Local         buildinfo.Info
	Hosts         []string
	Now           time.Time
	Force         bool
	Nightly       bool
	TargetVersion string
}

type upgradeReport struct {
	Latest        releaseCacheEntry  `json:"latest"`
	CacheWarning  string             `json:"cacheWarning,omitempty"`
	Local         upgradeComponent   `json:"local"`
	Catch         []upgradeComponent `json:"catch,omitempty"`
	Force         bool               `json:"force,omitempty"`
	Nightly       bool               `json:"nightly,omitempty"`
	TargetVersion string             `json:"targetVersion,omitempty"`
}

type upgradeComponent struct {
	Name        string        `json:"name"`
	Host        string        `json:"host,omitempty"`
	Current     string        `json:"current,omitempty"`
	Latest      string        `json:"latest,omitempty"`
	Status      upgradeStatus `json:"status"`
	Reason      string        `json:"reason,omitempty"`
	InstallUser string        `json:"installUser,omitempty"`
	InstallHost string        `json:"installHost,omitempty"`
}

var fetchUpgradeLatestFn = fetchUpgradeLatest
var fetchUpgradeCatchInfoFn = fetchUpgradeCatchInfo

func upgradeKnownHosts(cfgLoc *projectConfigLocation, hostOverrideSet bool) []string {
	if hostOverrideSet || cfgLoc == nil || cfgLoc.Config == nil {
		return []string{Host()}
	}
	seen := map[string]struct{}{Host(): {}}
	for _, host := range cfgLoc.Config.AllHosts() {
		host = strings.TrimSpace(host)
		if host == "" {
			continue
		}
		seen[host] = struct{}{}
	}
	hosts := make([]string, 0, len(seen))
	for host := range seen {
		hosts = append(hosts, host)
	}
	sort.Strings(hosts)
	return hosts
}

func buildUpgradeReport(ctx context.Context, req upgradeCheckRequest) upgradeReport {
	now := req.Now
	if now.IsZero() {
		now = time.Now()
	}
	channel := upgradeTargetChannel(req.Local, req.Nightly)
	latest, latestErr := fetchUpgradeTarget(ctx, channel, now, req.TargetVersion)
	if req.Nightly {
		latest.Nightly = true
	}
	report := upgradeReport{Latest: latest, Force: req.Force, Nightly: req.Nightly, TargetVersion: strings.TrimSpace(req.TargetVersion)}
	// A failed refresh can still supply a cached comparison for "upgrade check".
	// Preserve the lookup error so installation never selects a stale target.
	if latestErr != nil && latest.Tag != "" {
		report.CacheWarning = fmt.Sprintf("release lookup failed: %v", latestErr)
		latestErr = nil
	}
	report.Local = classifyLocalUpgrade(req.Local, latest, latestErr, req.Force && report.CacheWarning == "")
	for _, host := range req.Hosts {
		report.Catch = append(report.Catch, checkCatchUpgrade(ctx, host, latest))
	}
	return report
}

func upgradeTargetChannel(local buildinfo.Info, nightly bool) buildinfo.Channel {
	if nightly {
		return buildinfo.ChannelNightly
	}
	return local.ReleaseChannel()
}

func classifyLocalUpgrade(local buildinfo.Info, latest releaseCacheEntry, latestErr error, force bool) upgradeComponent {
	row := upgradeComponent{Name: "yeet", Current: local.Version, Latest: latest.Tag}
	if latestErr != nil || latest.Tag == "" {
		row.Status = upgradeStatusUnknown
		row.Reason = "release information unavailable"
		if latestErr != nil {
			row.Reason = latestErr.Error()
		}
		return row
	}
	if force {
		row.Status = upgradeStatusReinstall
		return row
	}
	if currentVersionUnknown(local.Version) {
		row.Status = upgradeStatusUnknown
		row.Reason = "current version is unknown"
		return row
	}
	if !local.IsRelease() {
		row.Status = upgradeStatusDev
		row.Reason = "source/dev builds are not self-updated as release binaries"
		return row
	}
	row.Status = classifyUpgradeVersion(local.Version, latest)
	return row
}

func checkCatchUpgrade(ctx context.Context, host string, latest releaseCacheEntry) upgradeComponent {
	row := upgradeComponent{Name: "catch", Host: host}
	info, err := fetchUpgradeCatchInfoFn(ctx, host)
	if err != nil {
		row.Status = upgradeStatusUnreachable
		row.Reason = err.Error()
		return row
	}
	row.Current = info.Version
	row.InstallUser = info.InstallUser
	row.InstallHost = info.InstallHost
	base, _, _ := strings.Cut(info.Version, "+")
	// Standalone releases before the OS transition lacked the explicit field.
	if !info.Standalone && buildinfo.CompareSemver(base, "v0.12.0") >= 0 {
		row.Status = upgradeStatusHostManaged
		row.Reason = "on Yeet OS use sudo yeet-os upgrade"
		return row
	}
	return classifyStandaloneUpgrade(row, base, info.GOARCH, latest)
}

func classifyStandaloneUpgrade(row upgradeComponent, base, arch string, latest releaseCacheEntry) upgradeComponent {
	row.Status = upgradeStatusHostManaged
	switch {
	case latest.Tag == "":
		row.Status = upgradeStatusUnknown
		row.Reason = "release information unavailable"
	case latest.Nightly || (buildinfo.Info{Version: latest.Tag}).ReleaseChannel() != buildinfo.ChannelStable:
		row.Reason = "standalone Linux requires a stable release"
	case !hasStandaloneBundle(latest, arch):
		row.Reason = "no matching standalone Linux bundle and checksum"
	case (buildinfo.Info{Version: base}).ReleaseChannel() != buildinfo.ChannelStable:
		row.Status = upgradeStatusUnknown
		row.Reason = "cannot compare the installed Catch version"
	default:
		row.Latest = latest.Tag
		row.Status = classifyUpgradeVersion(base, latest)
		if row.Status == upgradeStatusUpdateAvailable {
			row.Reason = "standalone Linux, update on the host"
		}
	}
	return row
}

func hasStandaloneBundle(latest releaseCacheEntry, arch string) bool {
	archive, checksum, err := catchReleaseAssetNames("linux", arch)
	if err != nil {
		return false
	}
	_, _, err = resolveReleaseAssetURLs(latest.Assets, archive, checksum)
	return err == nil
}

func classifyUpgradeVersion(current string, latest releaseCacheEntry) upgradeStatus {
	current = strings.TrimSpace(current)
	target := strings.TrimSpace(latest.Tag)
	if latest.Nightly {
		if current == target {
			return upgradeStatusCurrent
		}
		return upgradeStatusUpdateAvailable
	}
	cmp := buildinfo.CompareSemver(current, target)
	if cmp < 0 {
		return upgradeStatusUpdateAvailable
	}
	if cmp > 0 {
		return upgradeStatusAhead
	}
	return upgradeStatusCurrent
}

func currentVersionUnknown(version string) bool {
	version = strings.TrimSpace(version)
	return version == "" || version == "unknown"
}

func fetchUpgradeTarget(ctx context.Context, channel buildinfo.Channel, now time.Time, version string) (releaseCacheEntry, error) {
	version = strings.TrimSpace(version)
	if version == "" {
		return fetchUpgradeLatestFn(ctx, channel, now)
	}
	if err := ctx.Err(); err != nil {
		return releaseCacheEntry{}, err
	}
	rel, err := fetchGitHubReleaseByTagFn(version)
	if err != nil {
		return releaseCacheEntry{}, err
	}
	return releaseCacheEntry{Tag: rel.TagName, PublishedAt: rel.PublishedAt, CheckedAt: now, Assets: rel.Assets}, nil
}

func fetchUpgradeLatest(ctx context.Context, channel buildinfo.Channel, now time.Time) (releaseCacheEntry, error) {
	cache := readUpdateCheckCache(updateCheckCacheFile)
	nightly := channel == buildinfo.ChannelNightly
	entry := cache.LatestStable
	if nightly {
		entry = cache.LatestNightly
		entry.Nightly = true
	}
	if err := ctx.Err(); err != nil {
		return releaseCacheEntry{}, err
	}
	rel, err := fetchGitHubReleaseFn(nightly)
	if err != nil {
		return entry, err
	}
	entry = releaseCacheEntry{Tag: rel.TagName, PublishedAt: rel.PublishedAt, CheckedAt: now, Assets: rel.Assets, Nightly: nightly}
	if nightly {
		cache.LatestNightly = entry
	} else {
		cache.LatestStable = entry
	}
	_ = writeUpdateCheckCache(updateCheckCacheFile, cache)
	return entry, nil
}

func fetchUpgradeCatchInfo(ctx context.Context, host string) (serverInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var info serverInfo
	if err := newRPCClient(host).Call(ctx, "catch.Info", nil, &info); err != nil {
		return serverInfo{}, fmt.Errorf("%s: %w", host, err)
	}
	return info, nil
}
