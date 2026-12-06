package main

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/ulikunitz/xz"

	"fetchit/modules"
)

// ANSI color palette
var (
	colReset  = modules.ColReset
	colDim    = modules.ColDim
	colBold   = modules.ColBold
	colAccent = modules.ColAccent
	colGreen  = modules.ColGreen
	colAmber  = modules.ColAmber
	colRed    = modules.ColRed
	colGutter = modules.ColGutter
	colText   = modules.ColText
	colMuted  = modules.ColMuted

	isTerminalStdout = modules.IsTerminalStdout
	isTerminalStdin  = modules.IsTerminalStdin
	spinnerChars     = modules.SpinnerChars
)

func initColors() {
	modules.InitColors()
	colReset = modules.ColReset
	colDim = modules.ColDim
	colBold = modules.ColBold
	colAccent = modules.ColAccent
	colGreen = modules.ColGreen
	colAmber = modules.ColAmber
	colRed = modules.ColRed
	colGutter = modules.ColGutter
	colText = modules.ColText
	colMuted = modules.ColMuted
	isTerminalStdout = modules.IsTerminalStdout
	isTerminalStdin = modules.IsTerminalStdin
}

func printHeader(outDir string) {
	shortDir := outDir
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if strings.HasPrefix(shortDir, home) {
			shortDir = "~" + strings.TrimPrefix(shortDir, home)
		}
	}

	w := 56
	title := ">_ fetchit"
	line1 := "v1.3 stable"
	line2 := "custom backend-engine"

	maxInner := w - 4
	if stringWidth(line2) > maxInner {
		line2 = truncateString(line2, maxInner)
	}

	pad := func(s string) string {
		sw := stringWidth(s)
		space := (w - 2) - 2 - sw
		if space < 0 {
			space = 0
		}
		return s + strings.Repeat(" ", space)
	}

	fmt.Printf("%s╭%s╮%s\n", colGutter, strings.Repeat("─", w-2), colReset)
	fmt.Printf("%s│%s %s%s%s %s│%s\n", colGutter, colReset, colBold, pad(title), colReset, colGutter, colReset)
	fmt.Printf("%s│%s %s %s│%s\n", colGutter, colReset, strings.Repeat(" ", w-4), colGutter, colReset)
	fmt.Printf("%s│%s %s%s%s %s│%s\n", colGutter, colReset, colMuted, pad(line1), colReset, colGutter, colReset)
	fmt.Printf("%s│%s %s%s%s %s│%s\n", colGutter, colReset, colMuted, pad(line2), colReset, colGutter, colReset)
	fmt.Printf("%s╰%s╯%s\n\n", colGutter, strings.Repeat("─", w-2), colReset)
}

// ---------------------------------------------------------------------------
// Module Type Aliases & Bindings
// ---------------------------------------------------------------------------

type (
	FileMeta      = modules.FileMeta
	RenameOptions = modules.RenameOptions
	Config        = modules.Config
)

var (
	DefaultRenameOptions = modules.DefaultRenameOptions
	ErrNoNamerInput      = modules.ErrNoNamerInput
	ErrNoNamingFields    = modules.ErrNoNamingFields
	generateFilename     = modules.GenerateFilename
	sanitizeBaseName     = modules.SanitizeBaseName
	resolvePath          = modules.ResolvePath
	moveFile             = modules.MoveFile

	runeWidth      = modules.RuneWidth
	stringWidth    = modules.StringWidth
	truncateString = modules.TruncateString

	logPhase = modules.LogPhase
	logSub   = modules.LogSub
	logSubKV = modules.LogSubKV
	logTool  = modules.LogTool
	logOK    = modules.LogOK
	logErr   = modules.LogErr
	logWarn  = modules.LogWarn

	getBinDir         = modules.GetBinDir
	ytDlpBinaryName   = modules.YtDlpBinaryName
	ffmpegBinaryName  = modules.FFmpegBinaryName
	ffprobeBinaryName = modules.FFprobeBinaryName

	drawProgressBar = modules.DrawProgressBar
	clearLine       = modules.ClearLine
	parsePercent    = modules.ParsePercent

	runCheckbox      = modules.RunCheckbox
	runWizardText    = modules.RunWizardText
	runMultiCheckbox = modules.RunMultiCheckbox

	isSpotifyURL             = modules.IsSpotifyURL
	runSpotifyDownload       = modules.RunSpotifyDownload
	isTidalURL               = modules.IsTidalURL
	runTidalDownload         = modules.RunTidalDownload
	isQobuzURL               = modules.IsQobuzURL
	runQobuzDownload         = modules.RunQobuzDownload
	runDownload              = modules.RunDownload
	runDownloadMulti         = modules.RunDownloadMulti
	runDownloadMultiResolved = modules.RunDownloadMultiResolved
	resolveMedia             = modules.ResolveMedia
	checkIsPlaylist          = modules.CheckIsPlaylist
	parseLinkInput           = modules.ParseLinkInput
	parseLinks               = modules.ParseLinks
	runWizardLinkInput       = modules.RunWizardLinkInput
)

func ytDlpDownloadURL() (string, error) {
	base := "https://github.com/yt-dlp/yt-dlp/releases/latest/download/"
	switch runtime.GOOS {
	case "windows":
		return base + "yt-dlp.exe", nil
	case "linux":
		if runtime.GOARCH == "arm64" {
			return base + "yt-dlp_linux_aarch64", nil
		}
		return base + "yt-dlp_linux", nil
	case "darwin":
		return base + "yt-dlp_macos", nil
	default:
		return "", fmt.Errorf("unsupported OS: %s", runtime.GOOS)
	}
}

func ffmpegDownloadURL() (string, string, error) {
	variant := "lgpl"
	if os.Getenv("FETCHIT_GPL") == "1" {
		variant = "gpl"
	}

	switch runtime.GOOS {
	case "windows":
		url := fmt.Sprintf("https://github.com/BtbN/FFmpeg-Builds/releases/download/latest/ffmpeg-master-latest-win64-%s.zip", variant)
		return url, "zip", nil
	case "linux":
		arch := "linux64"
		if runtime.GOARCH == "arm64" {
			arch = "linuxarm64"
		}
		url := fmt.Sprintf("https://github.com/BtbN/FFmpeg-Builds/releases/download/latest/ffmpeg-master-latest-%s-%s.tar.xz", arch, variant)
		return url, "tar.xz", nil
	case "darwin":
		if runtime.GOARCH == "arm64" {
			return "https://www.osxexperts.net/ffmpeg7arm.zip", "zip", nil
		}
		return "https://evermeet.cx/ffmpeg/getrelease/zip", "zip", nil
	default:
		return "", "", fmt.Errorf("unsupported OS: %s", runtime.GOOS)
	}
}

func downloadFile(url, destPath string) error {
	resp, err := http.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d for %s", resp.StatusCode, url)
	}

	tmpFile := destPath + ".tmp"
	f, err := os.OpenFile(tmpFile, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, resp.Body)
	f.Close()
	if err != nil {
		os.Remove(tmpFile)
		return err
	}
	return os.Rename(tmpFile, destPath)
}

func extractZip(zipPath, destDir string) error {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer r.Close()

	ffmpegBin := ffmpegBinaryName()
	ffprobeBin := ffprobeBinaryName()

	for _, f := range r.File {
		base := filepath.Base(f.Name)
		if strings.EqualFold(base, ffmpegBin) || strings.EqualFold(base, ffprobeBin) ||
			base == "ffmpeg" || base == "ffprobe" {
			targetName := base
			if runtime.GOOS == "windows" && !strings.HasSuffix(strings.ToLower(targetName), ".exe") {
				targetName += ".exe"
			}
			outPath := filepath.Join(destDir, targetName)

			rc, err := f.Open()
			if err != nil {
				return err
			}
			outFile, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
			if err != nil {
				rc.Close()
				return err
			}
			_, err = io.Copy(outFile, rc)
			rc.Close()
			outFile.Close()
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func extractTarXz(tarXzPath, destDir string) error {
	f, err := os.Open(tarXzPath)
	if err != nil {
		return err
	}
	defer f.Close()

	xzReader, err := xz.NewReader(f)
	if err != nil {
		return err
	}

	tarReader := tar.NewReader(xzReader)
	ffmpegBin := ffmpegBinaryName()
	ffprobeBin := ffprobeBinaryName()

	for {
		header, err := tarReader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}

		base := filepath.Base(header.Name)
		if base == ffmpegBin || base == ffprobeBin || base == "ffmpeg" || base == "ffprobe" {
			targetName := base
			if runtime.GOOS == "windows" && !strings.HasSuffix(strings.ToLower(targetName), ".exe") {
				targetName += ".exe"
			}
			outPath := filepath.Join(destDir, targetName)
			outFile, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
			if err != nil {
				return err
			}
			if _, err := io.Copy(outFile, tarReader); err != nil {
				outFile.Close()
				return err
			}
			outFile.Close()
		}
	}
	return nil
}

func ensureDependencies(binDir string, force bool) error {
	if modules.IsAndroid() {
		if force {
			_ = os.Remove(filepath.Join(binDir, ".ffmpeg_ok"))
		}
		if err := os.MkdirAll(binDir, 0755); err != nil {
			return err
		}
		if err := modules.MissingAndroidDependencies(binDir, ytDlpBinaryName(), ffmpegBinaryName(), modules.IsTermux(), os.Getenv("PREFIX"), nil, exec.LookPath); err != nil {
			return err
		}
		if err := preflightFFmpeg(binDir); err != nil {
			return err
		}
		if force {
			logOK("yt-dlp ready (Android/Termux)")
			logOK("ffmpeg ready (Android/Termux)")
		}
		return nil
	}

	if force {
		_ = os.RemoveAll(binDir)
	}
	if err := os.MkdirAll(binDir, 0755); err != nil {
		return err
	}

	ytDlpPath := filepath.Join(binDir, ytDlpBinaryName())
	ffmpegPath := filepath.Join(binDir, ffmpegBinaryName())

	_, errYt := os.Stat(ytDlpPath)
	_, errFf := os.Stat(ffmpegPath)

	needYt := force || os.IsNotExist(errYt)
	needFf := force || os.IsNotExist(errFf)

	if !needYt && !needFf {
		return preflightFFmpeg(binDir)
	}

	logPhase("Bootstrapping dependencies (yt-dlp & ffmpeg)...")

	stopSpinner := make(chan struct{})
	var wgSpinner sync.WaitGroup
	wgSpinner.Add(1)

	go func() {
		defer wgSpinner.Done()
		idx := 0
		for {
			select {
			case <-stopSpinner:
				if isTerminalStdout {
					fmt.Print("\r\033[K")
				}
				return
			default:
				if isTerminalStdout {
					fmt.Printf("\r  %s%s%s fetching tools...", colAccent, spinnerChars[idx%len(spinnerChars)], colReset)
				}
				idx++
				time.Sleep(100 * time.Millisecond)
			}
		}
	}()

	var errDlYt, errDlFf error
	var wg sync.WaitGroup

	if needYt {
		wg.Add(1)
		go func() {
			defer wg.Done()
			url, err := ytDlpDownloadURL()
			if err != nil {
				errDlYt = err
				return
			}
			errDlYt = downloadFile(url, ytDlpPath)
			if errDlYt == nil {
				_ = os.Chmod(ytDlpPath, 0755)
			}
		}()
	}

	if needFf {
		wg.Add(1)
		go func() {
			defer wg.Done()
			url, archiveType, err := ffmpegDownloadURL()
			if err != nil {
				errDlFf = err
				return
			}
			archiveExt := ".zip"
			if archiveType == "tar.xz" {
				archiveExt = ".tar.xz"
			}
			tmpArchive := filepath.Join(binDir, "ffmpeg_archive"+archiveExt)
			if err := downloadFile(url, tmpArchive); err != nil {
				errDlFf = err
				return
			}
			defer os.Remove(tmpArchive)

			if archiveType == "tar.xz" {
				errDlFf = extractTarXz(tmpArchive, binDir)
			} else {
				errDlFf = extractZip(tmpArchive, binDir)
			}
			if errDlFf == nil {
				_ = os.Chmod(filepath.Join(binDir, ffmpegBinaryName()), 0755)
				_ = os.Chmod(filepath.Join(binDir, ffprobeBinaryName()), 0755)
			}
		}()
	}

	wg.Wait()
	close(stopSpinner)
	wgSpinner.Wait()

	if errDlYt != nil {
		return fmt.Errorf("failed to download yt-dlp: %w", errDlYt)
	}
	if errDlFf != nil {
		return fmt.Errorf("failed to download ffmpeg: %w", errDlFf)
	}

	logOK("yt-dlp ready")
	logOK("ffmpeg ready")

	return preflightFFmpeg(binDir)
}

func preflightFFmpeg(binDir string) error {
	markerPath := filepath.Join(binDir, ".ffmpeg_ok")
	if _, err := os.Stat(markerPath); err == nil {
		return nil
	}

	ffmpegPath := modules.ResolveToolBinary(binDir, ffmpegBinaryName())
	cmd := exec.Command(ffmpegPath, "-hide_banner", "-encoders")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("failed to run ffmpeg encoders preflight: %w", err)
	}

	outStr := string(out)
	if !strings.Contains(outStr, "aac") && !strings.Contains(outStr, "libmp3lame") {
		return errors.New("ffmpeg appears broken (no aac/libmp3lame encoders)")
	}

	_ = os.WriteFile(markerPath, []byte("ok"), 0644)
	return nil
}

func interactiveWizard(cfg *Config) error {
	fmt.Printf("\r\n")

	// ── Step 1: URL ─────────────────────────────────────────────────────────
	urls, err := runWizardLinkInput("Paste link(s) (YouTube / Spotify / Tidal / Qobuz)")
	if err != nil {
		return err
	}
	if len(urls) == 0 {
		return errors.New("no URL provided")
	}
	cfg.URLs = urls

	fmt.Printf("\r\n")

	// Check if all URLs in batch are audio-only Hi-Res services (Qobuz / Tidal)
	allHiRes := true
	hiResService := ""
	for _, u := range cfg.URLs {
		if isQobuzURL(u) {
			if hiResService == "" {
				hiResService = "Qobuz"
			} else if hiResService != "Qobuz" {
				hiResService = "Qobuz/Tidal"
			}
		} else if isTidalURL(u) {
			if hiResService == "" {
				hiResService = "Tidal"
			} else if hiResService != "Tidal" {
				hiResService = "Qobuz/Tidal"
			}
		} else {
			allHiRes = false
			break
		}
	}

	// If only Qobuz or Tidal URLs are detected, it is audio-first (Hi-Res FLAC / MP3)
	if allHiRes {
		logSubKV("service", fmt.Sprintf("%s (Hi-Res via Lucida backend)", hiResService))
		fmtChoice, err := runCheckbox("Format", []string{"flac (Lossless)", "mp3 (320k)"}, 0)
		if err != nil {
			return err
		}
		if strings.HasPrefix(fmtChoice, "flac") {
			cfg.Format = "flac"
			cfg.Quality = "best"
		} else {
			cfg.Format = "mp3"
			cfg.Quality = "320k"
		}
		fmt.Printf("\r\n")
	} else {
		// ── Step 2: Media type ───────────────────────────────────────────────────
		mediaType, err := runCheckbox("Download type", []string{"video", "audio"}, 0)
		if err != nil {
			return err
		}

		fmt.Printf("\r\n")

		// ── Step 3: Format ───────────────────────────────────────────────────────
		var fmtOptions []string
		if mediaType == "video" {
			fmtOptions = []string{"original", "mp4", "mkv", "webm", "mov"}
		} else {
			fmtOptions = []string{"original", "mp3", "m4a", "opus", "flac", "wav", "aac"}
		}
		fmtChoice, err := runCheckbox("Format", fmtOptions, 0)
		if err != nil {
			return err
		}

		// "original" means we skip format conversion
		if fmtChoice == "original" {
			if mediaType == "video" {
				cfg.Format = "bestvideo+bestaudio/best"
			} else {
				cfg.Format = "bestaudio/best"
			}
		} else {
			cfg.Format = fmtChoice
		}

		fmt.Printf("\r\n")

		// ── Step 4: Quality ───────────────────────────────────────────────────────
		var qualOptions []string
		if mediaType == "video" {
			qualOptions = []string{"best", "original", "4k", "2k", "1080p", "720p", "480p", "360p"}
		} else {
			if fmtChoice == "flac" || fmtChoice == "wav" || fmtChoice == "original" {
				// lossless / original → no re-encoding quality choice
				cfg.Quality = "best"
				qualOptions = nil
			} else {
				qualOptions = []string{"best", "original", "320k", "256k", "192k", "128k"}
			}
		}

		if qualOptions != nil {
			qualChoice, err := runCheckbox("Quality", qualOptions, 0)
			if err != nil {
				return err
			}
			if qualChoice == "original" {
				cfg.Quality = "best"
			} else {
				cfg.Quality = strings.TrimSuffix(qualChoice, "p") // strip trailing 'p' for video labels
			}
			fmt.Printf("\r\n")
		}
	}

	// ── Step 5: Filename options (multi-checkbox) ────────────────────────────
	namingLabels := []string{"include artist", "include album", "include title", "track numbering (playlists)"}
	namingDefaults := []bool{
		cfg.NamingOpts.IncludeArtist,
		cfg.NamingOpts.IncludeAlbum,
		cfg.NamingOpts.IncludeTitle,
		cfg.NamingOpts.IncludeNumbering,
	}
	namingResult, err := runMultiCheckbox("Filename — include fields", namingLabels, namingDefaults)
	if err != nil {
		return err
	}
	cfg.NamingOpts.IncludeArtist = namingResult[0]
	cfg.NamingOpts.IncludeAlbum = namingResult[1]
	cfg.NamingOpts.IncludeTitle = namingResult[2]
	cfg.NamingOpts.IncludeNumbering = namingResult[3]

	// Guard: at least title must be on
	if !cfg.NamingOpts.IncludeTitle && !cfg.NamingOpts.IncludeArtist && !cfg.NamingOpts.IncludeAlbum {
		cfg.NamingOpts.IncludeTitle = true
		if cfg.Verbose {
			logWarn("custom namer received no active fields — failsafe fallback triggered: forced IncludeTitle=true")
		} else {
			logWarn("no fields selected — failsafe: defaulting to title")
		}
	}

	fmt.Printf("\r\n")

	return nil
}

func printHelp() {
	home, _ := os.UserHomeDir()
	defaultDir := modules.DefaultDownloadsDir(home, modules.IsAndroid(), modules.DirExists, os.TempDir())
	printHeader(defaultDir)

	fmt.Println(`Usage:
  fetchit [options] <url>...

Options:
  -f, --format <fmt>     video: mp4 mkv webm mov
                         audio: mp3 m4a opus flac wav aac
                         (default: mp4)
  -q, --quality <q>      video: best 8k 4k 2k 1440 1080 720 480 360
                         audio: best 320 256 192 128 (kbps)
                         (default: best)
  -o, --output <dir>     initial save directory (default: $HOME/Downloads)
  --country <code>       service/proxy country code (e.g. us, gb, auto)
  --cf-clearance <tok>   Cloudflare clearance cookie for Lucida proxy
  --user-agent <ua>      custom User-Agent string
  -V, --verbose          show full yt-dlp log stream and detailed info
  --debug                implies --verbose, plus stderr dumps on resolve fail
  --bootstrap            clean re-download yt-dlp and ffmpeg
  --clean                remove cache directory
  -y, --yes              skip end-of-run prompts (for CI/scripting)
  -m, --mp3              donwload in mp3
  -v, --mp4              download in mp4
  -n, --dry-run          give resolved yt-dlp argv, don't download
  --no-artist            omit artist from output filename
  --no-numbering         omit track numbering in playlist downloads
  -x, --connections int  parallel connections for chunked download (default 8)
  --min-split-size <sz>  minimum file size to split, e.g. 10M, 5M (default 10M)
  --no-multithread       disable parallel chunked downloader (use yt-dlp directly)
  --no-tags              skip embedding text metadata tags
  --no-cover             skip embedding front cover art
  --verify-metadata      verify YouTube/Spotify audio metadata via fingerprint
  --no-verify-metadata   disable post-download fingerprint verification
  --fingerprint-backend  acoustid|audd|auto (default: auto; keys via FETCHIT_ACOUSTID_KEY / FETCHIT_AUDD_KEY)
  -h, --help             list command
  --version              version installed

no args will routed to interactive wizard.`)
}

// ---------------------------------------------------------------------------
// Main Entry Point
// ---------------------------------------------------------------------------

func main() {
	modules.InitAndroidRuntime()
	initColors()

	homeDir, _ := os.UserHomeDir()
	defaultDownloads := modules.DefaultDownloadsDir(homeDir, modules.IsAndroid(), modules.DirExists, os.TempDir())

	cfg := &Config{
		Format:     "mp4",
		Quality:    "best",
		OutputDir:  defaultDownloads,
		NamingOpts: DefaultRenameOptions(false),
	}

	var showHelp bool
	var showVersion bool
	var mp3Flag bool
	var mp4Flag bool
	var noArtistFlag bool
	var includeAlbumFlag bool
	var numberingFlag bool
	var noNumberingFlag bool
	var connectionsFlag int
	var minSplitSizeStr string
	var noMultithreadFlag bool
	var noTagsFlag bool
	var noCoverFlag bool
	var verifyMetadataFlag bool
	var noVerifyMetadataFlag bool
	var fingerprintBackendFlag string

	fs := flag.NewFlagSet("fetchit", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	fs.StringVar(&cfg.Format, "f", cfg.Format, "")
	fs.StringVar(&cfg.Format, "format", cfg.Format, "")
	fs.StringVar(&cfg.Quality, "q", cfg.Quality, "")
	fs.StringVar(&cfg.Quality, "quality", cfg.Quality, "")
	fs.StringVar(&cfg.OutputDir, "o", cfg.OutputDir, "")
	fs.StringVar(&cfg.OutputDir, "output", cfg.OutputDir, "")
	fs.StringVar(&cfg.Country, "country", "auto", "")
	fs.StringVar(&cfg.CFClearance, "cf-clearance", "", "")
	fs.StringVar(&cfg.UserAgent, "user-agent", "", "")
	fs.BoolVar(&cfg.Verbose, "V", false, "")
	fs.BoolVar(&cfg.Verbose, "verbose", false, "")
	fs.BoolVar(&cfg.Debug, "debug", false, "")
	fs.BoolVar(&cfg.Bootstrap, "bootstrap", false, "")
	fs.BoolVar(&cfg.Clean, "clean", false, "")
	fs.BoolVar(&cfg.AssumeYes, "y", false, "")
	fs.BoolVar(&cfg.AssumeYes, "yes", false, "")
	fs.BoolVar(&mp3Flag, "m", false, "")
	fs.BoolVar(&mp3Flag, "mp3", false, "")
	fs.BoolVar(&mp4Flag, "v", false, "")
	fs.BoolVar(&mp4Flag, "mp4", false, "")
	fs.BoolVar(&cfg.DryRun, "n", false, "")
	fs.BoolVar(&cfg.DryRun, "dry-run", false, "")
	fs.BoolVar(&noArtistFlag, "no-artist", false, "")
	fs.BoolVar(&includeAlbumFlag, "album", false, "")
	fs.BoolVar(&includeAlbumFlag, "include-album", false, "")
	fs.BoolVar(&numberingFlag, "numbering", false, "")
	fs.BoolVar(&noNumberingFlag, "no-numbering", false, "")
	fs.BoolVar(&showHelp, "h", false, "")
	fs.BoolVar(&showHelp, "help", false, "")
	fs.BoolVar(&showVersion, "version", false, "")
	fs.IntVar(&connectionsFlag, "x", 8, "")
	fs.IntVar(&connectionsFlag, "connections", 8, "")
	fs.StringVar(&minSplitSizeStr, "min-split-size", "10M", "")
	fs.BoolVar(&noMultithreadFlag, "no-multithread", false, "")
	fs.BoolVar(&noTagsFlag, "no-tags", false, "")
	fs.BoolVar(&noCoverFlag, "no-cover", false, "")
	fs.BoolVar(&verifyMetadataFlag, "verify-metadata", false, "")
	fs.BoolVar(&noVerifyMetadataFlag, "no-verify-metadata", false, "")
	fs.StringVar(&fingerprintBackendFlag, "fingerprint-backend", "auto", "")

	if err := fs.Parse(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	if showVersion {
		fmt.Println("fetchit 1.0")
		return
	}

	if showHelp {
		printHelp()
		return
	}

	if mp3Flag {
		cfg.Format = "mp3"
	} else if mp4Flag {
		cfg.Format = "mp4"
	}

	if noArtistFlag {
		cfg.NamingOpts.IncludeArtist = false
	}
	if includeAlbumFlag {
		cfg.NamingOpts.IncludeAlbum = true
	}
	if noNumberingFlag {
		cfg.NamingOpts.IncludeNumbering = false
		cfg.ExplicitNumbering = true
	} else if numberingFlag {
		cfg.NamingOpts.IncludeNumbering = true
		cfg.ExplicitNumbering = true
	}

	if !cfg.NamingOpts.IncludeTitle && !cfg.NamingOpts.IncludeArtist && !cfg.NamingOpts.IncludeAlbum {
		cfg.NamingOpts.IncludeTitle = true
		if cfg.Verbose {
			logWarn("custom namer: no fields enabled, failsafe forced title")
		} else {
			logWarn("custom namer: failsafe enabled (title)")
		}
	}

	if cfg.Debug {
		cfg.Verbose = true
	}

	cfg.Connections = connectionsFlag
	cfg.NoMultithread = noMultithreadFlag
	cfg.NoTags = noTagsFlag
	cfg.NoCover = noCoverFlag
	if minSplitSizeStr != "" {
		if sz, szErr := modules.ParseSplitSize(minSplitSizeStr); szErr == nil {
			cfg.MinSplitSize = sz
		}
	}

	backend := strings.ToLower(strings.TrimSpace(fingerprintBackendFlag))
	switch backend {
	case "", "auto":
		cfg.FingerprintBackend = "auto"
	case "acoustid", "audd":
		cfg.FingerprintBackend = backend
	default:
		fmt.Fprintf(os.Stderr, "Error: invalid --fingerprint-backend %q (expected acoustid, audd, or auto)\n", fingerprintBackendFlag)
		os.Exit(1)
	}

	if noVerifyMetadataFlag {
		cfg.VerifyMetadata = false
	} else if verifyMetadataFlag {
		cfg.VerifyMetadata = true
	} else {
		cfg.VerifyMetadata = strings.TrimSpace(os.Getenv("FETCHIT_ACOUSTID_KEY")) != "" ||
			strings.TrimSpace(os.Getenv("FETCHIT_AUDD_KEY")) != ""
	}

	binDir, err := getBinDir()
	if err != nil {
		logErr(fmt.Sprintf("could not determine cache dir: %v", err))
		os.Exit(1)
	}

	if cfg.Clean {
		cacheRoot := filepath.Dir(binDir)
		if err := modules.SafeCleanRoot(cacheRoot, os.Getenv("PREFIX")); err != nil {
			logErr(err.Error())
			os.Exit(1)
		}
		logPhase(fmt.Sprintf("Cleaning cache directory: %s", cacheRoot))
		if err := os.RemoveAll(cacheRoot); err != nil {
			logErr(fmt.Sprintf("failed to clean cache: %v", err))
			os.Exit(1)
		}
		logOK("Cache directory removed")
		return
	}

	printHeader(cfg.OutputDir)

	if err := ensureDependencies(binDir, cfg.Bootstrap); err != nil {
		logErr(fmt.Sprintf("bootstrap failed: %v", err))
		os.Exit(1)
	}

	if cfg.Bootstrap && len(fs.Args()) == 0 {
		return
	}

	var rawInputs []string
	if len(fs.Args()) > 0 {
		rawInputs = fs.Args()
	} else if !isTerminalStdin {
		// Non-interactive / piped stdin (e.g. cat links.txt | fetchit)
		data, err := io.ReadAll(os.Stdin)
		if err == nil && len(data) > 0 {
			rawInputs = []string{string(data)}
		}
	}

	cfg.URLs = parseLinkInput(rawInputs...)
	if len(cfg.URLs) == 0 {
		if err := interactiveWizard(cfg); err != nil {
			logErr(fmt.Sprintf("wizard failed: %v", err))
			os.Exit(1)
		}
	}

	_ = os.MkdirAll(cfg.OutputDir, 0755)

	startTime := time.Now()
	var allSavedFiles []string
	failedCount := 0

	for idx, url := range cfg.URLs {
		if isSpotifyURL(url) {
			logPhase(fmt.Sprintf("[%d/%d] Spotify: %s", idx+1, len(cfg.URLs), url))
			saved, spErr := runSpotifyDownload(cfg, binDir, url)
			if spErr != nil {
				failedCount++
			}
			allSavedFiles = append(allSavedFiles, saved...)
			continue
		}

		if isTidalURL(url) {
			logPhase(fmt.Sprintf("[%d/%d] Tidal: %s", idx+1, len(cfg.URLs), url))
			saved, tdErr := runTidalDownload(cfg, binDir, url)
			if tdErr != nil {
				failedCount++
			}
			allSavedFiles = append(allSavedFiles, saved...)
			continue
		}

		if isQobuzURL(url) {
			logPhase(fmt.Sprintf("[%d/%d] Qobuz: %s", idx+1, len(cfg.URLs), url))
			saved, qbErr := runQobuzDownload(cfg, binDir, url)
			if qbErr != nil {
				failedCount++
			}
			allSavedFiles = append(allSavedFiles, saved...)
			continue
		}

		logPhase(fmt.Sprintf("[%d/%d] Resolving %s", idx+1, len(cfg.URLs), url))

		printMeta := func(info *modules.ResolveInfo) {
			if info == nil {
				return
			}
			if info.Title != "" {
				logSubKV("title", truncateString(info.Title, 40))
			}
			if info.Duration != "" && info.Duration != "NA" {
				logSubKV("duration", info.Duration)
			}
			if info.Channel != "" && info.Channel != "unknown" {
				logSubKV("channel", info.Channel)
			}
		}

		var saved []string
		var dlErr error
		if cfg.NoMultithread {
			info, err := resolveMedia(binDir, url, cfg.Debug)
			if err != nil {
				if cfg.Verbose {
					logWarn(fmt.Sprintf("could not resolve: %v", err))
				} else {
					logWarn("could not resolve — skipping")
				}
				failedCount++
				continue
			}
			printMeta(info)
			saved, dlErr = runDownload(cfg, binDir, url)
		} else {
			saved, dlErr = runDownloadMultiResolved(cfg, binDir, url, printMeta)
		}
		if dlErr != nil {
			failedCount++
		}
		allSavedFiles = append(allSavedFiles, saved...)
	}

	// Calculate total size
	var totalBytes int64
	for _, f := range allSavedFiles {
		if fi, err := os.Stat(f); err == nil {
			totalBytes += fi.Size()
		}
	}
	totalMiB := float64(totalBytes) / (1024 * 1024)
	elapsedSec := int(time.Since(startTime).Seconds())

	fmt.Printf("\n%s%s%s\n", colGutter, strings.Repeat("─", 54), colReset)
	failMsg := ""
	if failedCount > 0 {
		failMsg = fmt.Sprintf(" · %s%d failed%s", colRed, failedCount, colReset)
	}
	fmt.Printf("  %d files · %.1f MiB · %ds%s\n\n", len(allSavedFiles), totalMiB, elapsedSec, failMsg)

	// Post-download relocation prompt
	if !cfg.AssumeYes && isTerminalStdin && len(allSavedFiles) > 0 {
		cleanOutputDir := resolvePath(cfg.OutputDir)
		fmt.Printf("Save to [%s]: ", cleanOutputDir)
		reader := bufio.NewReader(os.Stdin)
		newDirInput, _ := reader.ReadString('\n')
		newDirInput = strings.TrimSpace(newDirInput)

		if newDirInput != "" {
			targetDir := resolvePath(newDirInput)
			if targetDir != "" && targetDir != cleanOutputDir {
				if err := os.MkdirAll(targetDir, 0755); err != nil {
					if cfg.Verbose {
						logErr(fmt.Sprintf("failed to create destination directory [%s]: %v", targetDir, err))
					} else {
						logErr(fmt.Sprintf("cannot create destination directory: %s", targetDir))
					}
				} else {
					if cfg.Verbose {
						logSubKV("dest-dir", targetDir)
					}

					movedCount := 0
					failCount := 0
					dirsToCheck := make(map[string]bool)

					for _, src := range allSavedFiles {
						cleanSrc := resolvePath(src)
						if _, err := os.Stat(cleanSrc); err != nil {
							if cfg.Verbose {
								logWarn(fmt.Sprintf("skip missing source file: %s", cleanSrc))
							}
							continue
						}

						rel, err := filepath.Rel(cleanOutputDir, cleanSrc)
						if err != nil || strings.HasPrefix(rel, "..") {
							rel = filepath.Base(cleanSrc)
						}

						dest := filepath.Join(targetDir, rel)
						destDir := filepath.Dir(dest)
						if err := os.MkdirAll(destDir, 0755); err != nil {
							failCount++
							if cfg.Verbose {
								logErr(fmt.Sprintf("failed to create target folder %s: %v", destDir, err))
							}
							continue
						}

						if cfg.Verbose {
							logSub(fmt.Sprintf("moving %s → %s", filepath.Base(cleanSrc), dest))
						}

						if err := moveFile(cleanSrc, dest); err != nil {
							failCount++
							if cfg.Verbose {
								logErr(fmt.Sprintf("failed to move %s: %v", filepath.Base(cleanSrc), err))
							}
						} else {
							movedCount++
							srcParent := filepath.Dir(cleanSrc)
							if srcParent != cleanOutputDir {
								dirsToCheck[srcParent] = true
							}
						}
					}

					// Clean up empty source subdirectories
					for dir := range dirsToCheck {
						if entries, err := os.ReadDir(dir); err == nil && len(entries) == 0 {
							_ = os.Remove(dir)
							if cfg.Verbose {
								logSubKV("cleaned", dir)
							}
						}
					}

					if failCount == 0 && movedCount > 0 {
						logOK(fmt.Sprintf("moved %d file(s) → %s", movedCount, targetDir))
					} else if movedCount > 0 && failCount > 0 {
						if cfg.Verbose {
							logWarn(fmt.Sprintf("relocation partially completed: %d moved, %d failed", movedCount, failCount))
						} else {
							logWarn(fmt.Sprintf("moved %d file(s) → %s (%d failed)", movedCount, targetDir, failCount))
						}
					} else if movedCount == 0 && failCount > 0 {
						if cfg.Verbose {
							logErr(fmt.Sprintf("relocation failed: 0 of %d file(s) moved to %s", len(allSavedFiles), targetDir))
						} else {
							logErr(fmt.Sprintf("failed to move files to %s", targetDir))
						}
					}
				}
			}
		}

		fmt.Print("\nPress Enter to exit…")
		_, _ = reader.ReadString('\n')
	}
}
