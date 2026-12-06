//go:build ignore

// prepare_runtime.go fetches pinned Android Python 3.11.6, builds/caches minimal
// API-21 shared FFmpeg/FFprobe (LGPLv2.1+ with LAME/Opus/zlib), fetches yt-dlp
// zipapp and Mozilla cacert.pem, compiles the API-21 libytdlp.so launcher, prunes
// unused Python C extensions and stdlib directories, and populates jniLibs/assets.
package main

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

const (
	chaquoVersion = "3.11.6-0"
	ffmpegVersion = "7.1.1"
	lameVersion   = "3.100"
	opusVersion   = "1.5.2"
	ytdlpVersion  = "2026.11.23"

	ffmpegSHA256 = "733984395e0dbbe5c046abda2dc49a5544e7e0e1e2366bba849222ae9e3a03b1"
	lameSHA256   = "ddfe36cab873794038ae2c1210557ad34857a4b6bdc515785d1da9e175b1da1e"
	opusSHA256   = "65c1d2f78b9f2fb20082c38cbe47c951ad5839345876e46941612ee87f9a7ce1"
)

type abiSpec struct {
	abi          string
	goBinaryName string
	clangTriple  string
}

var abiSpecs = []abiSpec{
	{abi: "arm64-v8a", goBinaryName: "fetchit-android-arm64-v8a", clangTriple: "aarch64-linux-android21-clang"},
	{abi: "armeabi-v7a", goBinaryName: "fetchit-android-armeabi-v7a", clangTriple: "armv7a-linux-androideabi21-clang"},
	{abi: "x86_64", goBinaryName: "fetchit-android-x86_64", clangTriple: "x86_64-linux-android21-clang"},
	{abi: "x86", goBinaryName: "fetchit-android-x86", clangTriple: "i686-linux-android21-clang"},
}

var ffmpegLibs = []string{
	"libffmpeg.so",
	"libffprobe.so",
	"libavcodec.so",
	"libavfilter.so",
	"libavformat.so",
	"libavutil.so",
	"libswresample.so",
	"libswscale.so",
}

// Python C extensions never used by yt-dlp or its stdlib dependencies (sqlite3 is optional).
var prunedPythonDynload = map[string]bool{
	"_sqlite3.so":           true,
	"_decimal.so":           true,
	"_lzma.so":              true,
	"_bz2.so":               true,
	"_pickle.so":            true,
	"_multiprocessing.so":   true,
	"_csv.so":               true,
	"_zoneinfo.so":          true,
	"audioop.so":            true,
	"cmath.so":              true,
	"ossaudiodev.so":        true,
	"syslog.so":             true,
	"termios.so":            true,
	"_lsprof.so":            true,
	"_xxsubinterpreters.so": true,
	"_xxtestfuzz.so":        true,
	"xxlimited.so":          true,
	"xxlimited_35.so":       true,
}

var prunedStdlibPrefixes = []string{
	"distutils/",
	"lib2to3/",
	"unittest/",
	"pydoc_data/",
	"idlelib/",
	"tkinter/",
	"turtledemo/",
	"ensurepip/",
	"venv/",
	"test/",
	"sqlite3/",
	"multiprocessing/",
	"lib-dynload/",
	"curses/",
	"xmlrpc/",
}

var prunedStdlibFiles = map[string]bool{
	"pydoc.pyc":       true,
	"doctest.pyc":     true,
	"turtle.pyc":      true,
	"_pydecimal.pyc":  true,
	"decimal.pyc":     true,
	"pdb.pyc":         true,
	"mailbox.pyc":     true,
	"pickletools.pyc": true,
}

func main() {
	rootDir, err := findRepoRoot()
	must(err)

	androidDir := filepath.Join(rootDir, "android")
	cacheDir := filepath.Join(androidDir, ".runtime-cache")
	srcCacheDir := filepath.Join(cacheDir, "src")
	jniDir := filepath.Join(androidDir, "app", "src", "main", "jniLibs")
	assetsDir := filepath.Join(androidDir, "app", "src", "main", "assets", "runtime")
	must(os.MkdirAll(srcCacheDir, 0755))
	must(os.MkdirAll(assetsDir, 0755))

	sdkDir := resolveSDKDir(androidDir)
	if sdkDir == "" {
		fail("Android SDK not found; set ANDROID_HOME/ANDROID_SDK_ROOT or android/local.properties")
	}
	ndkRoot, ndkBinDir, err := resolveNDKPaths(sdkDir)
	must(err)
	fmt.Printf("Using NDK toolchain: %s\n", ndkBinDir)

	// 1. Download pinned artifacts into android/.runtime-cache/
	must(ensureCachedFile(
		fmt.Sprintf("https://ffmpeg.org/releases/ffmpeg-%s.tar.xz", ffmpegVersion),
		filepath.Join(srcCacheDir, fmt.Sprintf("ffmpeg-%s.tar.xz", ffmpegVersion)),
		ffmpegSHA256,
	))
	must(ensureCachedFile(
		fmt.Sprintf("https://downloads.sourceforge.net/project/lame/lame/%s/lame-%s.tar.gz", lameVersion, lameVersion),
		filepath.Join(srcCacheDir, fmt.Sprintf("lame-%s.tar.gz", lameVersion)),
		lameSHA256,
	))
	must(ensureCachedFile(
		fmt.Sprintf("https://downloads.xiph.org/releases/opus/opus-%s.tar.gz", opusVersion),
		filepath.Join(srcCacheDir, fmt.Sprintf("opus-%s.tar.gz", opusVersion)),
		opusSHA256,
	))

	stdlibZip := filepath.Join(cacheDir, fmt.Sprintf("target-%s-stdlib-pyc.zip", chaquoVersion))
	must(ensureCachedFile(
		fmt.Sprintf("https://repo1.maven.org/maven2/com/chaquo/python/target/%s/target-%s-stdlib-pyc.zip", chaquoVersion, chaquoVersion),
		stdlibZip,
		"",
	))

	ytdlpZip := filepath.Join(cacheDir, fmt.Sprintf("yt-dlp-%s.zip", ytdlpVersion))
	must(ensureCachedFile(
		fmt.Sprintf("https://github.com/yt-dlp/yt-dlp/releases/download/%s/yt-dlp", ytdlpVersion),
		ytdlpZip,
		"",
	))

	cacertPem := filepath.Join(cacheDir, "cacert.pem")
	must(ensureCachedFile("https://curl.se/ca/cacert.pem", cacertPem, ""))

	must(pruneStdlibZip(stdlibZip, filepath.Join(assetsDir, "python-stdlib.zip")))
	must(copyFile(ytdlpZip, filepath.Join(assetsDir, "yt-dlp.zip"), 0644))
	must(copyFile(cacertPem, filepath.Join(assetsDir, "cacert.pem"), 0644))

	launcherSrc := filepath.Join(androidDir, "native", "ytdlp_launcher.c")
	ffmpegScript := filepath.Join(androidDir, "scripts", "build_ffmpeg.sh")
	bashBin, err := resolveBash()
	must(err)

	for _, spec := range abiSpecs {
		fmt.Printf("Preparing ABI %s...\n", spec.abi)
		abiOutDir := filepath.Join(jniDir, spec.abi)
		must(os.MkdirAll(abiOutDir, 0755))
		must(cleanExistingSOs(abiOutDir))

		// Copy static Go binary -> libfetchit.so
		goBin := filepath.Join(rootDir, "dist", "android", spec.goBinaryName)
		if _, err := os.Stat(goBin); err != nil {
			fail("missing static Go binary %s (run build.sh/build.bat or build-apk first)", goBin)
		}
		must(copyFile(goBin, filepath.Join(abiOutDir, "libfetchit.so"), 0755))

		// Build/reuse cached minimal API-21 shared FFmpeg/FFprobe (zero libc++_shared.so)
		must(installMinimalFFmpegABI(bashBin, ffmpegScript, cacheDir, ndkRoot, spec.abi, abiOutDir))

		// Download & extract pruned Chaquopy Python target for this ABI
		targetZip := filepath.Join(cacheDir, fmt.Sprintf("target-%s-%s.zip", chaquoVersion, spec.abi))
		must(ensureCachedFile(
			fmt.Sprintf("https://repo1.maven.org/maven2/com/chaquo/python/target/%s/target-%s-%s.zip", chaquoVersion, chaquoVersion, spec.abi),
			targetZip,
			"",
		))
		incDir := filepath.Join(cacheDir, "include-"+spec.abi)
		must(extractPythonABI(targetZip, spec.abi, abiOutDir, incDir))

		// Compile API-21 libytdlp.so C launcher against this ABI's Python headers
		clangName := spec.clangTriple
		if runtime.GOOS == "windows" {
			clangName += ".cmd"
		}
		clangBin := filepath.Join(ndkBinDir, clangName)
		outYtdlp := filepath.Join(abiOutDir, "libytdlp.so")
		cmd := exec.Command(
			clangBin,
			"-Os", "-s", "-Wall", "-Wextra", "-Werror",
			"-fPIE", "-pie",
			"-I"+filepath.Join(incDir, "include", "python3.11"),
			launcherSrc,
			"-ldl",
			"-o", outYtdlp,
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			fail("clang failed for %s: %v\n%s", spec.abi, err, string(out))
		}
		verifyABIOutputs(abiOutDir)
	}

	fmt.Println("Android native runtime prepared successfully.")
}

func findRepoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for i := 0; i < 5; i++ {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "", fmt.Errorf("could not locate go.mod from working directory")
}

func resolveSDKDir(androidDir string) string {
	for _, k := range []string{"ANDROID_HOME", "ANDROID_SDK_ROOT"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			if fi, err := os.Stat(filepath.Join(v, "ndk")); err == nil && fi.IsDir() {
				return v
			}
		}
	}
	data, err := os.ReadFile(filepath.Join(androidDir, "local.properties"))
	if err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "sdk.dir=") {
				val := strings.TrimPrefix(line, "sdk.dir=")
				val = strings.ReplaceAll(val, `\:`, `:`)
				val = strings.ReplaceAll(val, `\\`, `\`)
				val = strings.TrimSpace(val)
				if fi, err := os.Stat(val); err == nil && fi.IsDir() {
					return val
				}
			}
		}
	}
	return ""
}

func resolveNDKPaths(sdkDir string) (string, string, error) {
	var ndkRoot string
	for _, k := range []string{"ANDROID_NDK_HOME", "ANDROID_NDK_ROOT"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			if _, err := os.Stat(v); err == nil {
				ndkRoot = v
				break
			}
		}
	}
	if ndkRoot == "" {
		ndkParent := filepath.Join(sdkDir, "ndk")
		entries, err := os.ReadDir(ndkParent)
		if err != nil {
			return "", "", fmt.Errorf("failed reading %s: %w", ndkParent, err)
		}
		var vers []string
		for _, e := range entries {
			if e.IsDir() {
				vers = append(vers, e.Name())
			}
		}
		sort.Strings(vers)
		if len(vers) == 0 {
			return "", "", fmt.Errorf("no NDK installed under %s", ndkParent)
		}
		ndkRoot = filepath.Join(ndkParent, vers[len(vers)-1])
	}

	prebuiltDir := filepath.Join(ndkRoot, "toolchains", "llvm", "prebuilt")
	entries, err := os.ReadDir(prebuiltDir)
	if err != nil {
		return "", "", fmt.Errorf("missing llvm prebuilt dir %s: %w", prebuiltDir, err)
	}
	for _, e := range entries {
		if e.IsDir() {
			return ndkRoot, filepath.Join(prebuiltDir, e.Name(), "bin"), nil
		}
	}
	return "", "", fmt.Errorf("no host prebuilt under %s", prebuiltDir)
}

func resolveBash() (string, error) {
	if p, err := exec.LookPath("bash"); err == nil {
		// On Windows, avoid WSL C:\Windows\System32\bash.exe in favor of Git Bash when present.
		if runtime.GOOS != "windows" || !strings.Contains(strings.ToLower(p), `system32\bash.exe`) {
			return p, nil
		}
	}
	if runtime.GOOS == "windows" {
		if gitBin, err := exec.LookPath("git"); err == nil {
			cand := filepath.Join(filepath.Dir(filepath.Dir(gitBin)), "bin", "bash.exe")
			if _, err := os.Stat(cand); err == nil {
				return cand, nil
			}
		}
		for _, cand := range []string{
			`C:\Program Files\Git\bin\bash.exe`,
			`C:\Program Files\Git\usr\bin\bash.exe`,
		} {
			if _, err := os.Stat(cand); err == nil {
				return cand, nil
			}
		}
	}
	return "", fmt.Errorf("bash not found; install Git for Windows or bash to build minimal FFmpeg")
}

func ensureCachedFile(url, dst, expectedSHA256 string) error {
	if fi, err := os.Stat(dst); err == nil && fi.Size() > 0 {
		if expectedSHA256 == "" {
			return nil
		}
		got, err := fileSHA256(dst)
		if err == nil && got == expectedSHA256 {
			return nil
		}
		fmt.Printf("Checksum mismatch for cached %s, re-downloading...\n", filepath.Base(dst))
		_ = os.Remove(dst)
	}
	fmt.Printf("Downloading %s...\n", url)
	client := &http.Client{Timeout: 10 * time.Minute}
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d fetching %s", resp.StatusCode, url)
	}
	tmp := dst + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return err
	}
	h := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(f, h), resp.Body)
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(tmp)
		return copyErr
	}
	if closeErr != nil {
		_ = os.Remove(tmp)
		return closeErr
	}
	got := hex.EncodeToString(h.Sum(nil))
	if expectedSHA256 != "" && got != expectedSHA256 {
		_ = os.Remove(tmp)
		return fmt.Errorf("sha256 mismatch for %s: got %s want %s", filepath.Base(dst), got, expectedSHA256)
	}
	fmt.Printf("  saved %s (sha256: %s)\n", filepath.Base(dst), got[:16])
	return os.Rename(tmp, dst)
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func cleanExistingSOs(dir string) error {
	matches, err := filepath.Glob(filepath.Join(dir, "*.so"))
	if err != nil {
		return err
	}
	for _, m := range matches {
		if err := os.Remove(m); err != nil {
			return err
		}
	}
	return nil
}

func installMinimalFFmpegABI(bashBin, scriptPath, cacheDir, ndkRoot, abi, outDir string) error {
	cmd := exec.Command(bashBin, scriptPath, abi, cacheDir, ndkRoot)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("build_ffmpeg.sh %s failed: %w", abi, err)
	}
	cachedDir := filepath.Join(cacheDir, "ffmpeg-"+ffmpegVersion, abi)
	for _, lib := range ffmpegLibs {
		if err := copyFile(filepath.Join(cachedDir, lib), filepath.Join(outDir, lib), 0755); err != nil {
			return err
		}
	}
	return nil
}

func pruneStdlibZip(srcZip, dstZip string) error {
	zr, err := zip.OpenReader(srcZip)
	if err != nil {
		return err
	}
	defer zr.Close()

	tmp := dstZip + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return err
	}
	zw := zip.NewWriter(out)

	kept, skipped := 0, 0
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || shouldPruneStdlibEntry(f.Name) {
			skipped++
			continue
		}
		hdr := f.FileHeader
		hdr.Method = zip.Deflate
		w, err := zw.CreateHeader(&hdr)
		if err != nil {
			_ = zw.Close()
			_ = out.Close()
			_ = os.Remove(tmp)
			return err
		}
		rc, err := f.Open()
		if err != nil {
			_ = zw.Close()
			_ = out.Close()
			_ = os.Remove(tmp)
			return err
		}
		_, copyErr := io.Copy(w, rc)
		_ = rc.Close()
		if copyErr != nil {
			_ = zw.Close()
			_ = out.Close()
			_ = os.Remove(tmp)
			return copyErr
		}
		kept++
	}
	if err := zw.Close(); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	fmt.Printf("Pruned python-stdlib.zip: kept %d entries, dropped %d unused entries\n", kept, skipped)
	return os.Rename(tmp, dstZip)
}

func shouldPruneStdlibEntry(name string) bool {
	if prunedStdlibFiles[name] {
		return true
	}
	for _, p := range prunedStdlibPrefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

func extractPythonABI(targetZip, abi, outDir, incDir string) error {
	zr, err := zip.OpenReader(targetZip)
	if err != nil {
		return err
	}
	defer zr.Close()

	jniPrefix := "jniLibs/" + abi + "/"
	dynPrefix := "lib-dynload/" + abi + "/"
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		switch {
		case strings.HasPrefix(f.Name, jniPrefix) && strings.HasSuffix(f.Name, ".so"):
			base := filepath.Base(f.Name)
			if base == "libsqlite3_chaquopy.so" {
				continue
			}
			if err := extractZipFile(f, filepath.Join(outDir, base), 0755); err != nil {
				return err
			}
		case strings.HasPrefix(f.Name, dynPrefix) && strings.HasSuffix(f.Name, ".so"):
			base := filepath.Base(f.Name)
			if prunedPythonDynload[base] {
				continue
			}
			// Android packages/extracts only jniLibs/<abi>/lib*.so; C launcher maps module X -> libpy_X.so.
			if err := extractZipFile(f, filepath.Join(outDir, "libpy_"+base), 0755); err != nil {
				return err
			}
		case strings.HasPrefix(f.Name, "include/python3.11/"):
			dst := filepath.Join(incDir, filepath.FromSlash(f.Name))
			if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
				return err
			}
			if err := extractZipFile(f, dst, 0644); err != nil {
				return err
			}
		}
	}
	return nil
}

func verifyABIOutputs(dir string) {
	required := append([]string{
		"libfetchit.so",
		"libytdlp.so",
		"libpython3.11.so",
		"libssl_chaquopy.so",
		"libcrypto_chaquopy.so",
		"libpy__ssl.so",
		"libpy__socket.so",
		"libpy_zlib.so",
	}, ffmpegLibs...)

	for _, name := range required {
		p := filepath.Join(dir, name)
		f, err := os.Open(p)
		if err != nil {
			fail("missing required ABI binary %s", p)
		}
		var hdr [4]byte
		_, _ = io.ReadFull(f, hdr[:])
		_ = f.Close()
		if string(hdr[:]) != "\x7fELF" {
			fail("expected ELF binary at %s", p)
		}
	}
	for _, banned := range []string{"libc++_shared.so", "libsqlite3_chaquopy.so", "libpy__sqlite3.so"} {
		if _, err := os.Stat(filepath.Join(dir, banned)); err == nil {
			fail("unexpected bloated library present: %s", filepath.Join(dir, banned))
		}
	}
}

func extractZipFile(f *zip.File, dst string, mode os.FileMode) error {
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, rc)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

func must(err error) {
	if err != nil {
		fail("%v", err)
	}
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "prepare_runtime error: "+format+"\n", args...)
	os.Exit(1)
}
