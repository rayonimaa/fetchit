//go:build linux || android

package modules

import (
	"context"
	"crypto/x509"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var androidInitOnce sync.Once

// InitAndroidRuntime applies Android/Termux runtime workarounds for static GOOS=linux binaries:
// writable TMPDIR fallback, Android/Termux root CA bundle injection, and DNS resolver fallback.
func InitAndroidRuntime() {
	if !IsAndroid() {
		return
	}
	androidInitOnce.Do(func() {
		if tmp := AndroidTempDirFallback(os.Getenv, ensureWritableDir); tmp != "" {
			_ = os.Setenv("TMPDIR", tmp)
		}
		if os.Getenv("LD_LIBRARY_PATH") == "" {
			if exe, err := os.Executable(); err == nil {
				exeDir := filepath.Dir(exe)
				if fileExists(filepath.Join(exeDir, "libavutil.so")) || fileExists(filepath.Join(exeDir, "libpython3.11.so")) {
					_ = os.Setenv("LD_LIBRARY_PATH", exeDir)
				}
			}
		}

		prefix := os.Getenv("PREFIX")
		var certFiles []string
		if sslFile := strings.TrimSpace(os.Getenv("SSL_CERT_FILE")); sslFile != "" {
			certFiles = append(certFiles, sslFile)
		}
		if prefix != "" {
			certFiles = append(certFiles,
				filepath.Join(prefix, "etc", "tls", "cert.pem"),
				filepath.Join(prefix, "etc", "ssl", "certs", "ca-certificates.crt"),
				filepath.Join(prefix, "etc", "ssl", "cert.pem"),
			)
		}
		certDirs := []string{
			"/apex/com.android.conscrypt/cacerts",
			"/system/etc/security/cacerts",
			"/data/misc/keychain/certs-added",
		}
		if pool, count := LoadAndroidCertPool(certFiles, certDirs); count > 0 {
			x509.SetFallbackRoots(pool)
		}

		if data, err := os.ReadFile("/etc/resolv.conf"); err == nil && len(ParseResolvConf(string(data))) > 0 {
			return
		}

		var resolvPaths []string
		if prefix != "" {
			resolvPaths = append(resolvPaths, filepath.Join(prefix, "etc", "resolv.conf"))
		}
		var servers []string
		if rawDNS := strings.TrimSpace(os.Getenv("FETCHIT_DNS")); rawDNS != "" {
			servers = ParseGetpropDNS(strings.Split(rawDNS, ",")...)
		}
		if len(servers) == 0 {
			servers = DiscoverAndroidDNS(resolvPaths, readAndroidDNSProps, defaultAndroidDNSFallbacks)
		}
		if len(servers) == 0 {
			return
		}

		net.DefaultResolver.PreferGo = true
		dialer := &net.Dialer{Timeout: 5 * time.Second}
		net.DefaultResolver.Dial = func(ctx context.Context, network, address string) (net.Conn, error) {
			if IsLoopbackDNSTarget(address) {
				address = AndroidDNSServerForTarget(address, servers)
			}
			return dialer.DialContext(ctx, network, address)
		}
	})
}

func ensureWritableDir(dir string) bool {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return false
	}
	f, err := os.CreateTemp(dir, ".fetchit-tmp-*")
	if err != nil {
		return false
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true
}

func readAndroidDNSProps(props []string) []string {
	var vals []string
	for _, prop := range props {
		ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
		out, err := exec.CommandContext(ctx, "/system/bin/getprop", prop).Output()
		cancel()
		if err != nil {
			continue
		}
		if s := strings.TrimSpace(string(out)); s != "" {
			vals = append(vals, s)
		}
	}
	return vals
}
