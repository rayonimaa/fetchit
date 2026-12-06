package modules

import (
	"crypto/x509"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

var defaultAndroidDNSFallbacks = []string{"1.1.1.1:53", "8.8.8.8:53"}

func fileExists(p string) bool {
	if p == "" {
		return false
	}
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir()
}

// DirExists reports whether p exists and is a directory.
func DirExists(p string) bool {
	if p == "" {
		return false
	}
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

func pathExists(p string) bool {
	if p == "" {
		return false
	}
	_, err := os.Stat(p)
	return err == nil
}

// IsTermuxEnv reports whether the provided env lookup reflects a Termux shell.
func IsTermuxEnv(getenv func(string) string) bool {
	if getenv == nil {
		return false
	}
	if getenv("TERMUX_VERSION") != "" {
		return true
	}
	return strings.Contains(getenv("PREFIX"), "com.termux")
}

// IsAndroidEnv reports whether the runtime environment is Android (native, Termux, or adb shell).
func IsAndroidEnv(getenv func(string) string, stat func(string) bool) bool {
	if runtime.GOOS == "android" {
		return true
	}
	if IsTermuxEnv(getenv) {
		return true
	}
	if getenv != nil && (getenv("ANDROID_ROOT") != "" || getenv("ANDROID_DATA") != "") {
		return true
	}
	return stat != nil && stat("/system/bin/app_process")
}

// IsTermux reports whether fetchit is running inside Termux.
func IsTermux() bool {
	return IsTermuxEnv(os.Getenv)
}

// IsAndroid reports whether fetchit is running on Android.
func IsAndroid() bool {
	return IsAndroidEnv(os.Getenv, pathExists)
}

// ToolEnvOverride returns the explicit env-var override path for yt-dlp, ffmpeg, or ffprobe, if set.
func ToolEnvOverride(name string, getenv func(string) string) string {
	if getenv == nil {
		return ""
	}
	var envKey string
	switch strings.ToLower(strings.TrimSuffix(filepath.Base(name), ".exe")) {
	case "yt-dlp":
		envKey = "FETCHIT_YTDLP"
	case "ffmpeg":
		envKey = "FETCHIT_FFMPEG"
	case "ffprobe":
		envKey = "FETCHIT_FFPROBE"
	default:
		return ""
	}
	return strings.TrimSpace(getenv(envKey))
}

// ResolveToolPath locates a CLI dependency in binDir, $PREFIX/bin (Termux), or PATH.
func ResolveToolPath(binDir, name, prefix string, stat func(string) bool, lookPath func(string) (string, error)) string {
	if stat == nil {
		stat = fileExists
	}
	if binDir != "" {
		cand := filepath.Join(binDir, name)
		if stat(cand) {
			return cand
		}
	}
	if prefix != "" {
		cand := filepath.Join(prefix, "bin", name)
		if stat(cand) {
			return cand
		}
	}
	if lookPath != nil {
		if p, err := lookPath(name); err == nil && p != "" {
			return p
		}
	}
	if binDir != "" {
		return filepath.Join(binDir, name)
	}
	return name
}

// ResolveToolPathWithEnv checks FETCHIT_* overrides before ResolveToolPath.
func ResolveToolPathWithEnv(binDir, name, prefix string, getenv func(string) string, stat func(string) bool, lookPath func(string) (string, error)) string {
	if override := ToolEnvOverride(name, getenv); override != "" {
		return override
	}
	return ResolveToolPath(binDir, name, prefix, stat, lookPath)
}

// ResolveToolBinary locates a CLI dependency (yt-dlp, ffmpeg, ffprobe) on the active host.
func ResolveToolBinary(binDir, name string) string {
	return ResolveToolPathWithEnv(binDir, name, os.Getenv("PREFIX"), os.Getenv, fileExists, exec.LookPath)
}

// ResolveFFmpegLocation returns the directory or explicit executable path for yt-dlp --ffmpeg-location.
func ResolveFFmpegLocation(binDir string) string {
	ff := ResolveToolBinary(binDir, FFmpegBinaryName())
	if fileExists(ff) {
		if filepath.Base(ff) != FFmpegBinaryName() {
			return ff
		}
		return filepath.Dir(ff)
	}
	return binDir
}

// MissingAndroidDependencies checks for Android/Termux yt-dlp and ffmpeg without fetching glibc Linux binaries.
func MissingAndroidDependencies(binDir, ytName, ffName string, isTermux bool, prefix string, stat func(string) bool, lookPath func(string) (string, error)) error {
	if stat == nil {
		stat = fileExists
	}
	var missing []string
	if !stat(ResolveToolPathWithEnv(binDir, ytName, prefix, os.Getenv, stat, lookPath)) {
		missing = append(missing, "yt-dlp")
	}
	if !stat(ResolveToolPathWithEnv(binDir, ffName, prefix, os.Getenv, stat, lookPath)) {
		missing = append(missing, "ffmpeg")
	}
	if len(missing) == 0 {
		return nil
	}
	if isTermux {
		return fmt.Errorf("missing %s on Android/Termux (upstream glibc Linux binaries cannot run on Android); install via: pkg install yt-dlp ffmpeg (or: pkg install python ffmpeg && pip install yt-dlp)", strings.Join(missing, " & "))
	}
	return fmt.Errorf("missing %s on Android (upstream glibc Linux binaries cannot run on Android); install via Termux (pkg install yt-dlp ffmpeg) or place Android-compatible binaries in %s or PATH", strings.Join(missing, " & "), binDir)
}

// SafeCleanRoot prevents --clean from removing system or Termux $PREFIX directories.
func SafeCleanRoot(cacheRoot, prefix string) error {
	clean := filepath.ToSlash(filepath.Clean(cacheRoot))
	if clean == "" || clean == "." || clean == "/" {
		return fmt.Errorf("refusing to remove unsafe directory %q", cacheRoot)
	}
	switch clean {
	case "/data", "/system", "/vendor", "/apex", "/sdcard", "/storage":
		return fmt.Errorf("refusing to remove protected Android directory %q", clean)
	}
	if prefix != "" {
		cleanPrefix := filepath.ToSlash(filepath.Clean(prefix))
		if clean == cleanPrefix || strings.HasPrefix(cleanPrefix, clean+"/") {
			return fmt.Errorf("refusing to remove Termux prefix directory %q", clean)
		}
	}
	return nil
}

// AndroidTempDirFallback picks a writable temporary directory when TMPDIR is unset on Android.
func AndroidTempDirFallback(getenv func(string) string, canWriteDir func(string) bool) string {
	if getenv == nil || canWriteDir == nil || getenv("TMPDIR") != "" {
		return ""
	}
	if prefix := getenv("PREFIX"); prefix != "" {
		cand := filepath.Join(prefix, "tmp")
		if canWriteDir(cand) {
			return cand
		}
	}
	if canWriteDir("/data/local/tmp") {
		return "/data/local/tmp"
	}
	return ""
}

// AndroidCacheDirFallback returns a writable cache parent directory when UserCacheDir fails on Android.
func AndroidCacheDirFallback(getenv func(string) string, statDir func(string) bool, tempDir string) string {
	if getenv != nil {
		if home := getenv("HOME"); home != "" {
			return filepath.Join(home, ".cache")
		}
	}
	if statDir != nil && statDir("/data/local/tmp") {
		return filepath.Join("/data/local/tmp", "fetchit-cache")
	}
	if tempDir != "" {
		return filepath.Join(tempDir, "fetchit-cache")
	}
	return "fetchit-cache"
}

// DefaultDownloadsDir resolves the default download directory, avoiding relative paths when $HOME is unset on Android.
func DefaultDownloadsDir(homeDir string, isAndroid bool, statDir func(string) bool, tempDir string) string {
	if homeDir != "" {
		return filepath.Join(homeDir, "Downloads")
	}
	if isAndroid {
		for _, cand := range []string{"/sdcard/Download", "/storage/emulated/0/Download"} {
			if statDir != nil && statDir(cand) {
				return cand
			}
		}
		if statDir != nil && statDir("/data/local/tmp") {
			return filepath.Join("/data/local/tmp", "Downloads")
		}
	}
	if tempDir != "" {
		return filepath.Join(tempDir, "Downloads")
	}
	return "Downloads"
}

// ParseResolvConf extracts unique host:53 nameserver addresses from resolv.conf text.
func ParseResolvConf(content string) []string {
	var servers []string
	seen := make(map[string]struct{})
	for _, rawLine := range strings.Split(content, "\n") {
		line := strings.TrimSpace(rawLine)
		if idx := strings.IndexAny(line, "#;"); idx >= 0 {
			line = strings.TrimSpace(line[:idx])
		}
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "nameserver" {
			continue
		}
		addr, err := netip.ParseAddr(fields[1])
		if err != nil {
			continue
		}
		hp := net.JoinHostPort(addr.String(), "53")
		if _, ok := seen[hp]; !ok {
			seen[hp] = struct{}{}
			servers = append(servers, hp)
		}
	}
	return servers
}

// ParseGetpropDNS extracts unique host:53 nameserver addresses from Android getprop values.
func ParseGetpropDNS(values ...string) []string {
	var servers []string
	seen := make(map[string]struct{})
	for _, v := range values {
		ip := strings.TrimSpace(v)
		if ip == "" {
			continue
		}
		addr, err := netip.ParseAddr(ip)
		if err != nil {
			continue
		}
		hp := net.JoinHostPort(addr.String(), "53")
		if _, ok := seen[hp]; !ok {
			seen[hp] = struct{}{}
			servers = append(servers, hp)
		}
	}
	return servers
}

// DiscoverAndroidDNS finds DNS servers from resolv.conf files, Android net.dns* properties, or fallbacks.
func DiscoverAndroidDNS(resolvPaths []string, getprops func([]string) []string, fallbacks []string) []string {
	for _, p := range resolvPaths {
		if p == "" {
			continue
		}
		data, err := os.ReadFile(p)
		if err == nil {
			if servers := ParseResolvConf(string(data)); len(servers) > 0 {
				return servers
			}
		}
	}
	if getprops != nil {
		vals := getprops([]string{"net.dns1", "net.dns2", "net.dns3", "net.dns4"})
		if servers := ParseGetpropDNS(vals...); len(servers) > 0 {
			return servers
		}
	}
	if len(fallbacks) > 0 {
		return append([]string(nil), fallbacks...)
	}
	return append([]string(nil), defaultAndroidDNSFallbacks...)
}

// IsLoopbackDNSTarget reports whether addr is Go's fallback loopback DNS endpoint.
func IsLoopbackDNSTarget(addr string) bool {
	return addr == "127.0.0.1:53" || addr == "[::1]:53" || addr == "::1:53"
}

// AndroidDNSServerForTarget selects a primary or secondary DNS server for Go's fallback queries.
func AndroidDNSServerForTarget(target string, servers []string) string {
	if len(servers) == 0 {
		return target
	}
	if (target == "[::1]:53" || target == "::1:53") && len(servers) > 1 {
		return servers[1]
	}
	return servers[0]
}

// LoadAndroidCertPool loads PEM certificates from cert files and Android hash directories.
func LoadAndroidCertPool(certFiles, certDirs []string) (*x509.CertPool, int) {
	pool := x509.NewCertPool()
	loaded := 0

	for _, file := range certFiles {
		if file == "" {
			continue
		}
		data, err := os.ReadFile(file)
		if err == nil && pool.AppendCertsFromPEM(data) {
			loaded++
		}
	}

	for _, dir := range certDirs {
		if dir == "" {
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			// Skip relative same-directory symlinks (Android CA alias hashes) to avoid duplicate parses.
			if entry.Type()&os.ModeSymlink != 0 {
				if target, err := os.Readlink(filepath.Join(dir, entry.Name())); err == nil && !strings.ContainsRune(target, filepath.Separator) {
					continue
				}
			}
			data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
			if err == nil && pool.AppendCertsFromPEM(data) {
				loaded++
			}
		}
	}

	return pool, loaded
}
