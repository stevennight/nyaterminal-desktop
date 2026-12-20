package updatecheck

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckFiltersDesktopReleases(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/NyaTerminal/releases" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[
			{"tag_name":"backend-v9.0.0","name":"ignored","html_url":"https://example.test/backend","draft":false,"prerelease":false,"published_at":"2026-01-03T00:00:00Z"},
			{"tag_name":"9.0.0","name":"unprefixed","html_url":"https://example.test/unprefixed","draft":false,"prerelease":false,"published_at":"2026-01-05T00:00:00Z"},
			{"tag_name":"v0.3.0","name":"Desktop 0.3.0","html_url":"https://example.test/desktop-030","draft":false,"prerelease":false,"published_at":"2026-01-02T00:00:00Z"},
			{"tag_name":"v0.4.0","name":"Desktop prerelease","html_url":"https://example.test/desktop-040","draft":false,"prerelease":true,"published_at":"2026-01-04T00:00:00Z"},
			{"tag_name":"v0.2.0","name":"Desktop 0.2.0","html_url":"https://example.test/desktop-020","draft":false,"prerelease":false,"published_at":"2026-01-01T00:00:00Z"}
		]`))
	}))
	defer server.Close()

	result, err := (Checker{
		HTTPClient:     server.Client(),
		BaseURL:        server.URL,
		Repository:     "acme/NyaTerminal",
		CurrentVersion: "v0.2.0",
	}).Check(context.Background(), ChannelStable)
	if err != nil {
		t.Fatal(err)
	}
	if result.Channel != ChannelStable {
		t.Fatalf("channel = %q, want %q", result.Channel, ChannelStable)
	}
	if !result.UpdateAvailable {
		t.Fatal("expected an update")
	}
	if result.LatestVersion != "v0.3.0" {
		t.Fatalf("latest version = %q, want v0.3.0", result.LatestVersion)
	}
	if result.ReleaseURL != "https://example.test/desktop-030" {
		t.Fatalf("release URL = %q", result.ReleaseURL)
	}
}

func TestCheckReportsNoUpdateForCurrentVersion(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[
			{"tag_name":"v0.3.0","name":"Desktop 0.3.0","html_url":"https://example.test/desktop-030","draft":false,"prerelease":false,"published_at":"2026-01-02T00:00:00Z"}
		]`))
	}))
	defer server.Close()

	result, err := (Checker{
		HTTPClient:     server.Client(),
		BaseURL:        server.URL,
		Repository:     "acme/NyaTerminal",
		CurrentVersion: "v0.3.0",
	}).Check(context.Background(), ChannelStable)
	if err != nil {
		t.Fatal(err)
	}
	if result.UpdateAvailable {
		t.Fatal("expected no update")
	}
}

func TestSelectInstallerMatchesArchitectureAndSetupNaming(t *testing.T) {
	assets := []githubReleaseAsset{
		{Name: "NyaTerminal_1.2.3_arm64-setup.exe"},
		{Name: "NyaTerminal_1.2.3_x64-setup.exe"},
		{Name: "NyaTerminal_1.2.3_windows_x64.zip"},
	}
	asset, ok := selectInstaller(assets, "amd64")
	if !ok || asset.Name != "NyaTerminal_1.2.3_x64-setup.exe" {
		t.Fatalf("selected installer = %q, %v", asset.Name, ok)
	}
	if _, ok := selectInstaller(assets, "386"); ok {
		t.Fatal("unexpected installer for unsupported architecture")
	}
}

func TestSelectInstallerForMacOSPrefersArchThenUniversal(t *testing.T) {
	universalOnly := []githubReleaseAsset{
		{Name: "NyaTerminal_1.2.3_x64-setup.exe"},
		{Name: "NyaTerminal_1.2.3_macos_universal.zip"},
		{Name: "NyaTerminal_1.2.3_macos_universal.dmg"},
	}
	asset, ok := selectInstallerForPlatform(universalOnly, "darwin", "arm64")
	if !ok || asset.Name != "NyaTerminal_1.2.3_macos_universal.dmg" {
		t.Fatalf("selected universal macOS installer = %q, %v", asset.Name, ok)
	}

	withArchSpecific := append(append([]githubReleaseAsset(nil), universalOnly...), githubReleaseAsset{
		Name: "NyaTerminal_1.2.3_macos_arm64.dmg",
	})
	asset, ok = selectInstallerForPlatform(withArchSpecific, "darwin", "arm64")
	if !ok || asset.Name != "NyaTerminal_1.2.3_macos_arm64.dmg" {
		t.Fatalf("selected arm64 macOS installer = %q, %v", asset.Name, ok)
	}
	asset, ok = selectInstallerForPlatform(withArchSpecific, "darwin", "amd64")
	if !ok || asset.Name != "NyaTerminal_1.2.3_macos_universal.dmg" {
		t.Fatalf("selected amd64 fallback macOS installer = %q, %v", asset.Name, ok)
	}
}

func TestParseVersionOutputAndHelperArgs(t *testing.T) {
	if got, ok := parseVersionOutput("NyaTerminal 1.0.21 built=2026-11-26T00:00:00Z"); !ok || got != "1.0.21" {
		t.Fatalf("parseVersionOutput = (%q, %v), want (1.0.21, true)", got, ok)
	}
	if got, ok := parseVersionOutput("NyaTerminal v1.0.21"); !ok || got != "1.0.21" {
		t.Fatalf("parseVersionOutput(v-prefixed) = (%q, %v), want (1.0.21, true)", got, ok)
	}
	if got, ok := parseVersionOutput("NyaTerminal 1.0.24-beta.2 built=2026-12-20T00:00:00Z"); !ok || got != "1.0.24-beta.2" {
		t.Fatalf("parseVersionOutput(beta) = (%q, %v), want (1.0.24-beta.2, true)", got, ok)
	}
	if _, ok := parseVersionOutput("NyaTerminal 0.1.0-dev"); ok {
		t.Fatal("accepted unstable dev version output")
	}
	if handled, _, _ := RunHelperIfRequested([]string{"--version"}); handled {
		t.Fatal("RunHelperIfRequested should ignore non-update flags")
	}
	if handled, code, err := RunHelperIfRequested([]string{applyUpdateFlag}); !handled || code == 0 || err == nil {
		t.Fatalf("RunHelperIfRequested missing flags = (%v, %d, %v)", handled, code, err)
	}
	bundle, ok := macOSAppBundlePath(filepath.FromSlash("/Applications/NyaTerminal.app/Contents/MacOS/NyaTerminal"))
	if !ok || bundle != filepath.FromSlash("/Applications/NyaTerminal.app") {
		t.Fatalf("macOSAppBundlePath = (%q, %v)", bundle, ok)
	}
}

func TestChecksumForFileRequiresExactFilename(t *testing.T) {
	hash := strings.Repeat("a", 64)
	checksums := hash + "  NyaTerminal_1.2.3_x64-setup.exe\n" +
		strings.Repeat("b", 64) + " *portable.zip\r\n"
	value, ok := checksumForFile(checksums, "NyaTerminal_1.2.3_x64-setup.exe")
	if !ok || value != hash {
		t.Fatalf("checksum = %q, %v", value, ok)
	}
	if _, ok := checksumForFile(checksums, "NyaTerminal_1.2.3_x64-setup.exe.bak"); ok {
		t.Fatal("matched a non-exact asset name")
	}
}

func TestValidateReleaseAssetRequiresConfiguredRepository(t *testing.T) {
	asset := githubReleaseAsset{
		Name:               "NyaTerminal_1.2.3_x64-setup.exe",
		BrowserDownloadURL: "https://github.com/acme/NyaTerminal/releases/download/v1.2.3/NyaTerminal_1.2.3_x64-setup.exe",
		Size:               42,
	}
	if err := validateReleaseAsset("acme/NyaTerminal", "v1.2.3", asset, 100); err != nil {
		t.Fatal(err)
	}
	asset.BrowserDownloadURL = "https://github.com/other/NyaTerminal/releases/download/v1.2.3/NyaTerminal_1.2.3_x64-setup.exe"
	if err := validateReleaseAsset("acme/NyaTerminal", "v1.2.3", asset, 100); err == nil {
		t.Fatal("accepted an asset from another repository")
	}
}

func TestCanonicalStableVersionRejectsPrereleases(t *testing.T) {
	for _, value := range []string{"v1.2.3-beta.1", "v01.2.3", "desktop-v1.2.3", "1.2"} {
		if _, ok := canonicalStableVersion(value); ok {
			t.Fatalf("accepted unstable version %q", value)
		}
	}
	if value, ok := canonicalStableVersion("v1.2.3"); !ok || value != "1.2.3" {
		t.Fatalf("stable version = %q, %v", value, ok)
	}
}

func TestDownloadInstallerVerifiesChecksumAndCleansFailures(t *testing.T) {
	payload := []byte("verified installer payload")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer server.Close()

	checker := Checker{HTTPClient: server.Client(), CurrentVersion: "1.0.0"}
	directory := t.TempDir()
	asset := githubReleaseAsset{
		Name:               "NyaTerminal_1.1.0_x64-setup.exe",
		BrowserDownloadURL: server.URL,
		Size:               int64(len(payload)),
	}
	expected := fmt.Sprintf("%x", sha256.Sum256(payload))
	path, err := checker.downloadInstaller(context.Background(), asset, expected, directory, "1.1.0")
	if err != nil {
		t.Fatal(err)
	}
	downloaded, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(downloaded) != string(payload) {
		t.Fatal("downloaded installer content differs")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	if _, err := checker.downloadInstaller(context.Background(), asset, strings.Repeat("0", 64), directory, "1.1.0"); err == nil {
		t.Fatal("accepted an installer with the wrong checksum")
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("failed download left %d temporary files", len(entries))
	}
}

func TestReleaseFromWebURLAcceptsOnlyConfiguredStableRelease(t *testing.T) {
	valid, _ := url.Parse("https://github.com/acme/NyaTerminal/releases/tag/v1.2.3")
	release, err := releaseFromWebURL("acme/NyaTerminal", valid)
	if err != nil || release.TagName != "v1.2.3" {
		t.Fatalf("release = %#v, error = %v", release, err)
	}
	for _, value := range []string{
		"https://example.com/acme/NyaTerminal/releases/tag/v1.2.3",
		"https://github.com/other/NyaTerminal/releases/tag/v1.2.3",
		"https://github.com/acme/NyaTerminal/releases/tag/v1.2.3-beta.1",
	} {
		candidate, _ := url.Parse(value)
		if _, err := releaseFromWebURL("acme/NyaTerminal", candidate); err == nil {
			t.Fatalf("accepted untrusted release URL %q", value)
		}
	}
	unprefixed, _ := url.Parse("https://github.com/acme/NyaTerminal/releases/tag/1.2.3")
	if _, err := releaseFromWebURL("acme/NyaTerminal", unprefixed); err == nil {
		t.Fatal("accepted a release tag without the required v prefix")
	}
}

func TestChecksumFileNamesRejectsPathsAndInvalidHashes(t *testing.T) {
	hash := strings.Repeat("a", 64)
	checksums := hash + "  NyaTerminal_1.2.3_x64-setup.exe\n" +
		hash + "  ../escape.exe\n" +
		strings.Repeat("z", 64) + "  invalid.exe\n"
	names := checksumFileNames(checksums)
	if len(names) != 1 || names[0] != "NyaTerminal_1.2.3_x64-setup.exe" {
		t.Fatalf("checksum file names = %#v", names)
	}
}

func TestDefaultChannelForVersion(t *testing.T) {
	cases := []struct {
		version string
		want    Channel
	}{
		{"1.0.24", ChannelStable},
		{"v1.0.24", ChannelStable},
		{"1.0.24-beta.1", ChannelBeta},
		{"v1.0.24-beta.10", ChannelBeta},
		{"1.0.24-rc.1", ChannelBeta},
		{"1.0.24-alpha.1", ChannelBeta},
		{"0.1.0-dev", ChannelStable},
		{"dev", ChannelStable},
		{"", ChannelStable},
	}
	for _, tc := range cases {
		if got := DefaultChannelForVersion(tc.version); got != tc.want {
			t.Fatalf("DefaultChannelForVersion(%q) = %q, want %q", tc.version, got, tc.want)
		}
	}
}

func TestAutomaticUpdateSupportReasonAllowsPrereleaseAndRejectsDev(t *testing.T) {
	if reason := automaticUpdateSupportReason("1.0.24-beta.1"); reason == "development-build" {
		t.Fatalf("prerelease build should not be treated as development-build")
	}
	if reason := automaticUpdateSupportReason("v1.0.24-rc.2"); reason == "development-build" {
		t.Fatalf("rc build should not be treated as development-build")
	}
	for _, devVersion := range []string{"0.1.0-dev", "dev", "invalid"} {
		if reason := automaticUpdateSupportReason(devVersion); reason != "development-build" {
			t.Fatalf("automaticUpdateSupportReason(%q) = %q, want development-build", devVersion, reason)
		}
	}
}

func TestCheckBetaChannelSelectsHighestSemVerAndSkipsDrafts(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[
			{"tag_name":"v1.0.25-beta.1","name":"Draft Beta","html_url":"https://example.test/draft","draft":true,"prerelease":true,"published_at":"2026-01-06T00:00:00Z"},
			{"tag_name":"v1.0.25-dev","name":"Dev","html_url":"https://example.test/dev","draft":false,"prerelease":true,"published_at":"2026-01-05T00:00:00Z"},
			{"tag_name":"v1.0.24-beta.2","name":"Beta 2","html_url":"https://example.test/b2","draft":false,"prerelease":true,"published_at":"2026-01-02T00:00:00Z"},
			{"tag_name":"v1.0.24-beta.10","name":"Beta 10","html_url":"https://example.test/b10","draft":false,"prerelease":true,"published_at":"2026-01-03T00:00:00Z"},
			{"tag_name":"v1.0.23","name":"Stable 23","html_url":"https://example.test/s23","draft":false,"prerelease":false,"published_at":"2026-01-01T00:00:00Z"}
		]`))
	}))
	defer server.Close()

	checker := Checker{
		HTTPClient:     server.Client(),
		BaseURL:        server.URL,
		Repository:     "acme/NyaTerminal",
		CurrentVersion: "1.0.24-beta.2",
	}

	// Smart default for 1.0.24-beta.2 should pick beta channel and find v1.0.24-beta.10.
	betaResult, err := checker.Check(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if betaResult.Channel != ChannelBeta {
		t.Fatalf("smart default channel = %q, want %q", betaResult.Channel, ChannelBeta)
	}
	if !betaResult.UpdateAvailable || betaResult.LatestVersion != "v1.0.24-beta.10" {
		t.Fatalf("beta result = %#v, want v1.0.24-beta.10 available", betaResult)
	}

	// Stable channel should ignore prereleases and report v1.0.23 (not newer than 1.0.24-beta.2).
	stableResult, err := checker.Check(context.Background(), ChannelStable)
	if err != nil {
		t.Fatal(err)
	}
	if stableResult.Channel != ChannelStable {
		t.Fatalf("stable channel = %q, want %q", stableResult.Channel, ChannelStable)
	}
	if stableResult.LatestVersion != "v1.0.23" || stableResult.UpdateAvailable {
		t.Fatalf("stable result = %#v, want v1.0.23 with UpdateAvailable=false", stableResult)
	}
}

func TestCheckBetaChannelPrefersNewerStableOverPrerelease(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[
			{"tag_name":"v1.0.24-beta.10","name":"Beta 10","html_url":"https://example.test/b10","draft":false,"prerelease":true,"published_at":"2026-01-03T00:00:00Z"},
			{"tag_name":"v1.0.24","name":"Stable 24","html_url":"https://example.test/s24","draft":false,"prerelease":false,"published_at":"2026-01-04T00:00:00Z"}
		]`))
	}))
	defer server.Close()

	result, err := (Checker{
		HTTPClient:     server.Client(),
		BaseURL:        server.URL,
		Repository:     "acme/NyaTerminal",
		CurrentVersion: "1.0.24-beta.10",
	}).Check(context.Background(), ChannelBeta)
	if err != nil {
		t.Fatal(err)
	}
	if !result.UpdateAvailable || result.LatestVersion != "v1.0.24" {
		t.Fatalf("result = %#v, want v1.0.24 available", result)
	}
}

func TestSelectInstallerForBetaFilenames(t *testing.T) {
	assets := []githubReleaseAsset{
		{Name: "NyaTerminal_1.0.24-beta.1_x64-setup.exe"},
		{Name: "NyaTerminal_1.0.24-beta.1_macos_universal.dmg"},
		{Name: "SHA256SUMS"},
	}
	win, ok := selectInstallerForPlatform(assets, "windows", "amd64")
	if !ok || win.Name != "NyaTerminal_1.0.24-beta.1_x64-setup.exe" {
		t.Fatalf("windows beta installer = %q, %v", win.Name, ok)
	}
	mac, ok := selectInstallerForPlatform(assets, "darwin", "arm64")
	if !ok || mac.Name != "NyaTerminal_1.0.24-beta.1_macos_universal.dmg" {
		t.Fatalf("darwin beta installer = %q, %v", mac.Name, ok)
	}
}

func TestResolveInstallPlanBetaAndStableValidation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[
			{
				"tag_name":"v1.0.24-beta.2",
				"name":"Beta 2",
				"html_url":"https://github.com/acme/NyaTerminal/releases/tag/v1.0.24-beta.2",
				"draft":false,
				"prerelease":true,
				"assets":[
					{"name":"NyaTerminal_1.0.24-beta.2_macos_universal.dmg","browser_download_url":"https://github.com/acme/NyaTerminal/releases/download/v1.0.24-beta.2/NyaTerminal_1.0.24-beta.2_macos_universal.dmg","size":1024},
					{"name":"NyaTerminal_1.0.24-beta.2_x64-setup.exe","browser_download_url":"https://github.com/acme/NyaTerminal/releases/download/v1.0.24-beta.2/NyaTerminal_1.0.24-beta.2_x64-setup.exe","size":2048},
					{"name":"SHA256SUMS","browser_download_url":"https://github.com/acme/NyaTerminal/releases/download/v1.0.24-beta.2/SHA256SUMS","size":128}
				]
			},
			{
				"tag_name":"v1.0.23",
				"name":"Stable 23",
				"html_url":"https://github.com/acme/NyaTerminal/releases/tag/v1.0.23",
				"draft":false,
				"prerelease":false,
				"assets":[
					{"name":"NyaTerminal_1.0.23_macos_universal.dmg","browser_download_url":"https://github.com/acme/NyaTerminal/releases/download/v1.0.23/NyaTerminal_1.0.23_macos_universal.dmg","size":1024},
					{"name":"SHA256SUMS","browser_download_url":"https://github.com/acme/NyaTerminal/releases/download/v1.0.23/SHA256SUMS","size":128}
				]
			}
		]`))
	}))
	defer server.Close()

	checker := Checker{
		HTTPClient:     server.Client(),
		BaseURL:        server.URL,
		Repository:     "acme/NyaTerminal",
		CurrentVersion: "1.0.24-beta.1",
	}

	// Valid beta upgrade on beta channel (macOS & Windows).
	plan, err := checker.resolveInstallPlan(context.Background(), "v1.0.24-beta.2", ChannelBeta, "darwin", "arm64")
	if err != nil {
		t.Fatalf("resolveInstallPlan(beta/darwin) failed: %v", err)
	}
	if plan.RequestedVersion != "1.0.24-beta.2" || plan.Installer.Name != "NyaTerminal_1.0.24-beta.2_macos_universal.dmg" {
		t.Fatalf("unexpected darwin beta install plan: %#v", plan)
	}
	winPlan, err := checker.resolveInstallPlan(context.Background(), "v1.0.24-beta.2", ChannelBeta, "windows", "amd64")
	if err != nil {
		t.Fatalf("resolveInstallPlan(beta/windows) failed: %v", err)
	}
	if winPlan.Installer.Name != "NyaTerminal_1.0.24-beta.2_x64-setup.exe" {
		t.Fatalf("unexpected windows beta install plan: %#v", winPlan)
	}

	// Reject requesting a beta prerelease on the stable channel.
	if _, err := checker.resolveInstallPlan(context.Background(), "v1.0.24-beta.2", ChannelStable, "darwin", "arm64"); err == nil {
		t.Fatal("expected stable channel to reject prerelease requested version")
	}

	// Reject stale beta version that is not the latest beta release.
	if _, err := checker.resolveInstallPlan(context.Background(), "v1.0.24-beta.3", ChannelBeta, "darwin", "arm64"); err == nil {
		t.Fatal("expected mismatching beta version to be rejected")
	}

	// Reject non-newer version.
	if _, err := checker.resolveInstallPlan(context.Background(), "v1.0.24-beta.1", ChannelBeta, "darwin", "arm64"); err == nil {
		t.Fatal("expected non-newer version to be rejected")
	}

	// Reject invalid channel in Check and DownloadAndInstall.
	if _, err := checker.Check(context.Background(), Channel("nightly")); err == nil {
		t.Fatal("expected invalid channel to be rejected in Check")
	}
	if err := checker.DownloadAndInstall(context.Background(), "v1.0.24-beta.2", Channel("nightly")); err == nil {
		t.Fatal("expected invalid channel to be rejected in DownloadAndInstall")
	}
}
