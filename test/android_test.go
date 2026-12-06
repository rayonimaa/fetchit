package test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"fetchit/modules"
)

func mapEnv(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestAndroidAndTermuxDetection(t *testing.T) {
	if modules.IsTermuxEnv(mapEnv(map[string]string{})) {
		t.Fatal("empty env detected as Termux")
	}
	if !modules.IsTermuxEnv(mapEnv(map[string]string{"TERMUX_VERSION": "0.118.0"})) {
		t.Fatal("TERMUX_VERSION not detected")
	}
	if !modules.IsTermuxEnv(mapEnv(map[string]string{"PREFIX": "/data/data/com.termux/files/usr"})) {
		t.Fatal("Termux PREFIX not detected")
	}
	if !modules.IsAndroidEnv(mapEnv(map[string]string{"ANDROID_ROOT": "/system"}), nil) {
		t.Fatal("ANDROID_ROOT not detected")
	}
	if !modules.IsAndroidEnv(mapEnv(map[string]string{}), func(p string) bool { return p == "/system/bin/app_process" }) {
		t.Fatal("/system/bin/app_process not detected")
	}
	if modules.IsAndroidEnv(mapEnv(map[string]string{"HOME": "/home/user"}), func(string) bool { return false }) {
		t.Fatal("plain Linux env falsely detected as Android")
	}
}

func TestResolveToolPathAndMissingAndroidDeps(t *testing.T) {
	binDir := filepath.Join("cache", "fetchit", "bin")
	prefix := filepath.Join("data", "data", "com.termux", "files", "usr")
	prefixYt := filepath.Join(prefix, "bin", "yt-dlp")
	prefixFf := filepath.Join(prefix, "bin", "ffmpeg")
	binYt := filepath.Join(binDir, "yt-dlp")

	// Prefers binDir, falls back to $PREFIX/bin, then PATH.
	got := modules.ResolveToolPath(binDir, "yt-dlp", prefix,
		func(p string) bool { return p == binYt || p == prefixYt },
		func(string) (string, error) { return "/usr/local/bin/yt-dlp", nil },
	)
	if got != binYt {
		t.Fatalf("got %q, want %q", got, binYt)
	}

	got = modules.ResolveToolPath(binDir, "ffmpeg", prefix,
		func(p string) bool { return p == prefixFf },
		nil,
	)
	if got != prefixFf {
		t.Fatalf("got %q, want %q", got, prefixFf)
	}

	got = modules.ResolveToolPath(binDir, "yt-dlp", prefix,
		func(p string) bool { return p == "/path/bin/yt-dlp" },
		func(string) (string, error) { return "/path/bin/yt-dlp", nil },
	)
	if got != "/path/bin/yt-dlp" {
		t.Fatalf("got %q, want PATH hit", got)
	}

	// Both present via Termux PREFIX + PATH -> nil.
	err := modules.MissingAndroidDependencies(binDir, "yt-dlp", "ffmpeg", true, prefix,
		func(p string) bool { return p == prefixFf || p == "/local/yt-dlp" },
		func(name string) (string, error) {
			if name == "yt-dlp" {
				return "/local/yt-dlp", nil
			}
			return "", errors.New("not found")
		},
	)
	if err != nil {
		t.Fatalf("unexpected error when tools present: %v", err)
	}

	// Missing in Termux reports pkg install instructions.
	err = modules.MissingAndroidDependencies(binDir, "yt-dlp", "ffmpeg", true, prefix,
		func(string) bool { return false },
		func(string) (string, error) { return "", errors.New("missing") },
	)
	if err == nil || !strings.Contains(err.Error(), "pkg install yt-dlp ffmpeg") {
		t.Fatalf("expected Termux install instruction, got: %v", err)
	}

	// Missing in plain Android reports non-Termux instructions + binDir.
	err = modules.MissingAndroidDependencies(binDir, "yt-dlp", "ffmpeg", false, "",
		func(string) bool { return false },
		func(string) (string, error) { return "", errors.New("missing") },
	)
	if err == nil || !strings.Contains(err.Error(), "glibc Linux binaries cannot run on Android") || !strings.Contains(err.Error(), binDir) {
		t.Fatalf("expected Android missing error, got: %v", err)
	}
}

func TestResolveToolBinaryEnvOverrides(t *testing.T) {
	tmp := t.TempDir()
	binDir := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		t.Fatal(err)
	}

	// Simulate Termux tools installed in $PREFIX/bin; env overrides must win cleanly while unset names preserve Termux lookup.
	prefix := filepath.Join(tmp, "termux-usr")
	termuxBin := filepath.Join(prefix, "bin")
	if err := os.MkdirAll(termuxBin, 0755); err != nil {
		t.Fatal(err)
	}
	termuxFfprobe := filepath.Join(termuxBin, "ffprobe")
	if err := os.WriteFile(termuxFfprobe, []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}

	ytOverride := filepath.Join(tmp, "libytdlp.so")
	ffOverride := filepath.Join(tmp, "libffmpeg.so")
	probeOverride := filepath.Join(tmp, "libffprobe.so")
	for _, p := range []string{ytOverride, ffOverride, probeOverride} {
		if err := os.WriteFile(p, []byte("elf"), 0755); err != nil {
			t.Fatal(err)
		}
	}

	t.Setenv("PREFIX", prefix)
	t.Setenv("FETCHIT_YTDLP", ytOverride)
	t.Setenv("FETCHIT_FFMPEG", ffOverride)
	t.Setenv("FETCHIT_FFPROBE", "")

	if got := modules.ResolveToolBinary(binDir, "yt-dlp"); got != ytOverride {
		t.Fatalf("FETCHIT_YTDLP override got %q, want %q", got, ytOverride)
	}
	if got := modules.ResolveToolBinary(binDir, "ffmpeg"); got != ffOverride {
		t.Fatalf("FETCHIT_FFMPEG override got %q, want %q", got, ffOverride)
	}
	// With FETCHIT_FFPROBE unset, Termux $PREFIX/bin fallback remains intact.
	if got := modules.ResolveToolBinary(binDir, "ffprobe"); got != termuxFfprobe {
		t.Fatalf("unset FETCHIT_FFPROBE got %q, want Termux %q", got, termuxFfprobe)
	}
	// ResolveFFmpegLocation preserves explicit libffmpeg.so filename for yt-dlp discovery of sibling libffprobe.so.
	if got := modules.ResolveFFmpegLocation(binDir); got != ffOverride {
		t.Fatalf("ResolveFFmpegLocation with libffmpeg.so got %q, want %q", got, ffOverride)
	}

	t.Setenv("FETCHIT_FFPROBE", probeOverride)
	if got := modules.ResolveToolBinary(binDir, "ffprobe"); got != probeOverride {
		t.Fatalf("FETCHIT_FFPROBE override got %q, want %q", got, probeOverride)
	}
	if err := modules.MissingAndroidDependencies(binDir, "yt-dlp", "ffmpeg", false, prefix, nil, nil); err != nil {
		t.Fatalf("MissingAndroidDependencies failed with valid overrides: %v", err)
	}

	t.Setenv("FETCHIT_YTDLP", filepath.Join(tmp, "missing-libytdlp.so"))
	if err := modules.MissingAndroidDependencies(binDir, "yt-dlp", "ffmpeg", false, prefix, nil, nil); err == nil {
		t.Fatal("expected MissingAndroidDependencies to reject nonexistent FETCHIT_YTDLP override")
	}
}

func TestSafeCleanRootAndPathFallbacks(t *testing.T) {
	prefix := "/data/data/com.termux/files/usr"
	for _, unsafe := range []string{"/", "/data", "/system", prefix, "/data/data/com.termux/files"} {
		if err := modules.SafeCleanRoot(unsafe, prefix); err == nil {
			t.Fatalf("expected SafeCleanRoot to reject %q", unsafe)
		}
	}
	if err := modules.SafeCleanRoot("/data/data/com.termux/files/home/.cache/fetchit", prefix); err != nil {
		t.Fatalf("unexpected SafeCleanRoot rejection: %v", err)
	}

	// TMPDIR fallback skips when already set, prefers $PREFIX/tmp then /data/local/tmp.
	if got := modules.AndroidTempDirFallback(mapEnv(map[string]string{"TMPDIR": "/custom/tmp"}), func(string) bool { return true }); got != "" {
		t.Fatalf("got %q when TMPDIR already set", got)
	}
	if got := modules.AndroidTempDirFallback(mapEnv(map[string]string{"PREFIX": "/data/data/com.termux/files/usr"}), func(p string) bool {
		return p == filepath.Join("/data/data/com.termux/files/usr", "tmp")
	}); got != filepath.Join("/data/data/com.termux/files/usr", "tmp") {
		t.Fatalf("got %q, want $PREFIX/tmp", got)
	}
	if got := modules.AndroidTempDirFallback(mapEnv(map[string]string{}), func(p string) bool { return p == "/data/local/tmp" }); got != "/data/local/tmp" {
		t.Fatalf("got %q, want /data/local/tmp", got)
	}

	if got := modules.DefaultDownloadsDir("", true, func(p string) bool { return p == "/sdcard/Download" }, "/tmp"); got != "/sdcard/Download" {
		t.Fatalf("got %q, want /sdcard/Download", got)
	}
	if got := modules.DefaultDownloadsDir("/data/data/com.termux/files/home", true, nil, "/tmp"); got != filepath.Join("/data/data/com.termux/files/home", "Downloads") {
		t.Fatalf("got %q", got)
	}
	if got := modules.AndroidCacheDirFallback(mapEnv(map[string]string{}), func(p string) bool { return p == "/data/local/tmp" }, "/tmp"); got != filepath.Join("/data/local/tmp", "fetchit-cache") {
		t.Fatalf("got %q", got)
	}
}

func TestAndroidDNSParsingAndDiscovery(t *testing.T) {
	resolv := `
# Termux comment
nameserver 9.9.9.9 ; inline comment
nameserver not-an-ip
nameserver 2606:4700:4700::1111
nameserver 9.9.9.9
`
	got := modules.ParseResolvConf(resolv)
	want := []string{"9.9.9.9:53", "[2606:4700:4700::1111]:53"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseResolvConf got %v, want %v", got, want)
	}

	gp := modules.ParseGetpropDNS("", "invalid", "10.0.2.3", "8.8.4.4", "10.0.2.3")
	if !reflect.DeepEqual(gp, []string{"10.0.2.3:53", "8.8.4.4:53"}) {
		t.Fatalf("ParseGetpropDNS got %v", gp)
	}

	tmp := t.TempDir()
	resolvPath := filepath.Join(tmp, "resolv.conf")
	if err := os.WriteFile(resolvPath, []byte("nameserver 94.140.14.14\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// Prefers resolv.conf over getprop/fallbacks.
	discovered := modules.DiscoverAndroidDNS([]string{resolvPath}, func([]string) []string {
		return []string{"8.8.8.8"}
	}, []string{"1.1.1.1:53"})
	if !reflect.DeepEqual(discovered, []string{"94.140.14.14:53"}) {
		t.Fatalf("got %v", discovered)
	}

	// Uses getprop when resolv.conf missing.
	discovered = modules.DiscoverAndroidDNS([]string{filepath.Join(tmp, "missing")}, func([]string) []string {
		return []string{"192.168.1.1", "192.168.1.2"}
	}, []string{"1.1.1.1:53"})
	if !reflect.DeepEqual(discovered, []string{"192.168.1.1:53", "192.168.1.2:53"}) {
		t.Fatalf("got %v", discovered)
	}

	// Falls back when neither resolv.conf nor getprop yields servers.
	discovered = modules.DiscoverAndroidDNS(nil, func([]string) []string { return nil }, nil)
	if !reflect.DeepEqual(discovered, []string{"1.1.1.1:53", "8.8.8.8:53"}) {
		t.Fatalf("got %v", discovered)
	}

	if !modules.IsLoopbackDNSTarget("127.0.0.1:53") || !modules.IsLoopbackDNSTarget("[::1]:53") || modules.IsLoopbackDNSTarget("8.8.8.8:53") {
		t.Fatal("IsLoopbackDNSTarget mismatch")
	}
	if modules.AndroidDNSServerForTarget("127.0.0.1:53", discovered) != "1.1.1.1:53" {
		t.Fatal("primary server selection mismatch")
	}
	if modules.AndroidDNSServerForTarget("[::1]:53", discovered) != "8.8.8.8:53" {
		t.Fatal("secondary server selection mismatch")
	}
}

func TestLoadAndroidCertPool(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Fetchit Test Android Root"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})

	dir := t.TempDir()
	bundle := filepath.Join(dir, "cert.pem")
	if err := os.WriteFile(bundle, pemBytes, 0644); err != nil {
		t.Fatal(err)
	}

	caDir := filepath.Join(dir, "cacerts")
	if err := os.MkdirAll(caDir, 0755); err != nil {
		t.Fatal(err)
	}
	// Mimic Android /system/etc/security/cacerts/<hash>.0 with OpenSSL text before PEM.
	androidHashPEM := append([]byte("Certificate:\n    Data:\n"), pemBytes...)
	if err := os.WriteFile(filepath.Join(caDir, "deadbeef.0"), androidHashPEM, 0644); err != nil {
		t.Fatal(err)
	}

	pool, count := modules.LoadAndroidCertPool([]string{bundle, filepath.Join(dir, "missing.pem")}, []string{caDir})
	if count != 2 || pool == nil {
		t.Fatalf("expected 2 loaded cert entries, got count=%d pool=%v", count, pool)
	}
}
