package modules

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"golang.org/x/sync/errgroup"
)

// isAudioFormat checks if the requested format is an audio container.
func isAudioFormat(fmtStr string) bool {
	switch strings.ToLower(fmtStr) {
	case "mp3", "m4a", "opus", "flac", "wav", "aac":
		return true
	default:
		return false
	}
}

// buildVideoFormatString generates the yt-dlp video format selector according to requested container and quality.
func buildVideoFormatString(fmtStr, quality string) string {
	f := strings.ToLower(fmtStr)
	var heightFilter string
	q := strings.ToLower(quality)
	switch q {
	case "best", "":
		heightFilter = ""
	case "8k":
		heightFilter = "[height<=4320]"
	case "4k":
		heightFilter = "[height<=2160]"
	case "2k", "1440":
		heightFilter = "[height<=1440]"
	default:
		num := ""
		for _, r := range q {
			if unicode.IsDigit(r) {
				num += string(r)
			}
		}
		if num != "" {
			heightFilter = fmt.Sprintf("[height<=%s]", num)
		}
	}

	vcodec := ""
	acodec := ""
	switch f {
	case "mp4":
		vcodec = "[vcodec^=avc1]"
		acodec = "[acodec^=mp4a]"
	case "webm":
		vcodec = "[vcodec^=vp9]"
		acodec = "[acodec^=opus]"
	}

	if vcodec != "" {
		return fmt.Sprintf("bestvideo%s%s+bestaudio%s/bestvideo%s+bestaudio/best%s/best",
			heightFilter, vcodec, acodec, heightFilter, heightFilter)
	}
	return fmt.Sprintf("bestvideo%s+bestaudio/best%s/best", heightFilter, heightFilter)
}

// checkIsPlaylist checks whether the specified URL points to a playlist with more than one item.
func checkIsPlaylist(binDir, url string, verbose bool) bool {
	lower := strings.ToLower(url)
	if !strings.Contains(lower, "list=") && !strings.Contains(lower, "/playlist") && !strings.Contains(lower, "/album") && !strings.Contains(lower, "/sets/") {
		return false
	}

	ytDlp := resolveToolBinary(binDir, ytDlpBinaryName())
	cmd := exec.Command(ytDlp, "--flat-playlist", "--skip-download", "--print", "%(playlist_count)s", url)
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if count, err := strconv.Atoi(l); err == nil && count > 1 {
			return true
		}
	}
	return false
}

// ResolveInfo contains metadata resolved for a video or playlist.
type ResolveInfo struct {
	Title         string
	Duration      string
	Channel       string
	PlaylistTitle string
}

// resolveMedia fetches metadata from yt-dlp without downloading the media.
func resolveMedia(binDir, url string, debug bool) (*ResolveInfo, error) {
	ytDlp := resolveToolBinary(binDir, ytDlpBinaryName())
	args := []string{
		"--no-warnings",
		"--skip-download",
		"--ffmpeg-location", resolveFFmpegLocation(binDir),
		"--print", "%(title)s",
		"--print", "%(duration_string)s",
		"--print", "%(uploader,channel|unknown)s",
		"--print", "%(playlist_title)s",
		url,
	}
	cmd := exec.Command(ytDlp, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		errMsg := strings.TrimSpace(stderr.String())
		if errMsg == "" {
			errMsg = err.Error()
		}
		if debug {
			logErr(fmt.Sprintf("resolve failed stderr dump:\n%s", errMsg))
		}
		return nil, errors.New(errMsg)
	}

	lines := strings.Split(string(out), "\n")
	info := &ResolveInfo{}
	if len(lines) > 0 {
		info.Title = strings.TrimSpace(lines[0])
	}
	if len(lines) > 1 {
		info.Duration = strings.TrimSpace(lines[1])
	}
	if len(lines) > 2 {
		info.Channel = strings.TrimSpace(lines[2])
	}
	if len(lines) > 3 {
		info.PlaylistTitle = strings.TrimSpace(lines[3])
	}
	return info, nil
}

// buildYtdlpOutputTemplate constructs a yt-dlp -o template string that
// honours the user's NamingOpts (artist / album / title / numbering).
//
// Uses yt-dlp conditional field formatting %(field&PREFIX%sSUFFIX|)s together with
// --output-na-placeholder "" so that absent metadata fields omit their separators cleanly
// and never leave trailing/leading/double " - " artifacts.
func buildYtdlpOutputTemplate(opts RenameOptions, isPL bool, outDir string) string {
	var b strings.Builder
	if isPL && opts.IncludeNumbering {
		b.WriteString("%(playlist_index&%02d - |)s")
	}
	if opts.IncludeArtist {
		b.WriteString("%(uploader,channel)s%(uploader,channel& - |)s")
	}
	if opts.IncludeAlbum {
		b.WriteString("%(album)s%(album& - |)s")
	}
	if opts.IncludeTitle || (!opts.IncludeArtist && !opts.IncludeAlbum) {
		b.WriteString("%(title)s")
	}
	b.WriteString(".%(ext)s")

	name := b.String()
	if isPL {
		return filepath.Join(outDir, "%(playlist_title|Playlist)s", name)
	}
	return filepath.Join(outDir, name)
}

// cleanupIntermediateFiles removes any leftover intermediate/pre-converted media files
// (e.g. .part, temporary webm/mp4 from audio extraction, unmerged streams)
// associated with the downloaded file.
func cleanupIntermediateFiles(finalPath string) {
	if finalPath == "" {
		return
	}
	dir := filepath.Dir(finalPath)
	base := filepath.Base(finalPath)
	ext := filepath.Ext(finalPath)
	stem := strings.TrimSuffix(base, ext)

	// 1. Clean up .part / .ytdl appended to the full filename (e.g. "Song.mp3.part")
	for _, suffix := range []string{".part", ".ytdl"} {
		partCandidate := filepath.Join(dir, base+suffix)
		if fi, err := os.Stat(partCandidate); err == nil && !fi.IsDir() {
			_ = os.Remove(partCandidate)
		}
	}

	// 2. Clean up intermediate formats sharing the same stem (e.g. "Song.webm", "Song.part")
	intermediateExts := []string{
		".part", ".ytdl", ".info.json",
		".webm", ".mp4", ".m4a", ".opus", ".ogg",
		".temp.mp4", ".temp.webm", ".temp.m4a",
		".meta.tmp" + ext, ".meta.bak" + ext,
		".jpg", ".webp", ".png",
	}

	for _, ie := range intermediateExts {
		if strings.EqualFold(ext, ie) {
			continue // Do not delete the target file itself
		}
		candidate := filepath.Join(dir, stem+ie)
		if fi, err := os.Stat(candidate); err == nil && !fi.IsDir() {
			_ = os.Remove(candidate)
		}
	}

	// 3. Clean up any leftover metadata temp/backup files for this stem regardless of extension
	if entries, err := os.ReadDir(dir); err == nil {
		tmpPrefix := stem + ".meta.tmp"
		bakPrefix := stem + ".meta.bak"
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			name := ent.Name()
			if strings.HasPrefix(name, tmpPrefix) || strings.HasPrefix(name, bakPrefix) {
				candidate := filepath.Join(dir, name)
				if candidate != finalPath {
					_ = os.Remove(candidate)
				}
			}
		}
	}
}

// runDownload downloads media from a YouTube or generic yt-dlp supported URL.
func runDownload(cfg *Config, binDir, url string) ([]string, error) {
	ytDlp := resolveToolBinary(binDir, ytDlpBinaryName())

	isPL := checkIsPlaylist(binDir, url, cfg.Verbose)

	tmpFileList, err := os.CreateTemp("", "fetchit-files-*.txt")
	if err != nil {
		return nil, err
	}
	tmpFilePath := tmpFileList.Name()
	tmpFileList.Close()
	defer os.Remove(tmpFilePath)

	// Respect user's NamingOpts for the output template
	namingOpts := cfg.NamingOpts
	namingOpts.IsPlaylist = isPL
	if !isPL && !cfg.ExplicitNumbering {
		namingOpts.IncludeNumbering = false
	}
	outputTemplate := buildYtdlpOutputTemplate(namingOpts, isPL, cfg.OutputDir)

	args := []string{
		"--newline",
		"--ffmpeg-location", resolveFFmpegLocation(binDir),
		"--output-na-placeholder", "",
		"--no-keep-video",
		"--no-write-thumbnail",
		"-o", outputTemplate,
		"--print-to-file", "after_move:filepath", tmpFilePath,
	}

	if isPL {
		args = append(args, "--yes-playlist")
	} else {
		args = append(args, "--no-playlist")
	}

	formatLower := strings.ToLower(cfg.Format)

	// "original" format: pass raw yt-dlp selector strings set by the wizard, no conversion.
	isOriginalVideo := formatLower == "bestvideo+bestaudio/best"
	isOriginalAudio := formatLower == "bestaudio/best"

	switch {
	case isOriginalVideo:
		args = append(args, "-f", "bestvideo+bestaudio/best")
	case isOriginalAudio:
		args = append(args, "-f", "bestaudio/best", "--extract-audio")
	case isAudioFormat(formatLower):
		args = append(args, "--extract-audio", "--audio-format", formatLower)
		qLower := strings.ToLower(cfg.Quality)
		if formatLower != "flac" && formatLower != "wav" {
			if qLower == "best" || qLower == "" {
				args = append(args, "--audio-quality", "0")
			} else {
				kbps := strings.TrimSuffix(qLower, "k")
				args = append(args, "--audio-quality", kbps+"K")
			}
		}
	default:
		// Standard video with format conversion
		formatStr := buildVideoFormatString(formatLower, cfg.Quality)
		args = append(args, "-f", formatStr, "--merge-output-format", formatLower)
	}

	// Metadata via FetchIt's shared FFmpeg tagger after download (using --write-info-json)
	if !cfg.NoTags || !cfg.NoCover {
		args = append(args, "--write-info-json", "--no-write-playlist-metafiles")
	}

	// Progress template or non-tty
	if !isTerminalStdout || cfg.Verbose {
		if !isTerminalStdout {
			args = append(args, "--no-progress")
		}
	} else {
		args = append(args, "--progress-template", "download:PROGRESS:%(progress._percent_str)s|%(progress._speed_str)s|%(progress._eta_str)s")
	}

	args = append(args, url)

	if cfg.Verbose {
		logTool(fmt.Sprintf("%s %s", ytDlp, strings.Join(args, " ")))
	}

	if cfg.DryRun {
		logSubKV("dry-run", fmt.Sprintf("%s %s", ytDlp, strings.Join(args, " ")))
		return nil, nil
	}

	cmd := exec.Command(ytDlp, args...)

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}

	if err := cmd.Start(); err != nil {
		return nil, err
	}

	var spinnerIdx int32
	var lastPct float64 = -1
	var lastSpeed, lastEta, lastStatus string
	lastStatus = "fetching media…"

	stopTicker := make(chan struct{})
	var tickerWG sync.WaitGroup
	if isTerminalStdout && !cfg.Verbose {
		tickerWG.Add(1)
		go func() {
			defer tickerWG.Done()
			ticker := time.NewTicker(100 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-stopTicker:
					return
				case <-ticker.C:
					idx := atomic.AddInt32(&spinnerIdx, 1)
					drawProgressBar(int(idx), lastPct, lastSpeed, lastEta, lastStatus)
				}
			}
		}()
	}

	processLine := func(line string) {
		line = strings.TrimSpace(line)
		if line == "" {
			return
		}

		if strings.HasPrefix(line, "PROGRESS:") {
			parts := strings.Split(strings.TrimPrefix(line, "PROGRESS:"), "|")
			if len(parts) >= 3 {
				lastPct = parsePercent(parts[0])
				lastSpeed = strings.TrimSpace(parts[1])
				lastEta = strings.TrimSpace(parts[2])
			}
			return
		}

		if strings.HasPrefix(line, "ERROR:") || strings.HasPrefix(line, "[error]") {
			clearLine()
			logErr(line)
			return
		}
		if strings.HasPrefix(line, "WARNING:") || strings.HasPrefix(line, "[warning]") {
			if strings.Contains(line, "JavaScript runtime") {
				return
			}
			clearLine()
			logWarn(line)
			return
		}

		switch {
		case strings.HasPrefix(line, "[download] Destination:"):
			lastStatus = "saving segments…"
		case strings.HasPrefix(line, "[Merger]"):
			lastStatus = "merging streams…"
		case strings.HasPrefix(line, "[ExtractAudio]"):
			lastStatus = "extracting audio…"
		case strings.HasPrefix(line, "[VideoConvertor]"):
			lastStatus = "converting format…"
		case strings.HasPrefix(line, "[EmbedThumbnail]"):
			lastStatus = "embedding cover art…"
		case strings.HasPrefix(line, "[Metadata]"):
			lastStatus = "writing metadata…"
		case strings.HasPrefix(line, "[MoveFiles]"):
			lastStatus = "moving final file…"
		case strings.HasPrefix(line, "[FixupM3u8]"):
			lastStatus = "fixing m3u8…"
		case strings.HasPrefix(line, "[ThumbnailsConvertor]"):
			lastStatus = "converting cover…"
		default:
			if cfg.Verbose {
				logSub(line)
			}
		}
	}

	go func() {
		scanner := bufio.NewScanner(stderrPipe)
		for scanner.Scan() {
			processLine(scanner.Text())
		}
	}()

	scanner := bufio.NewScanner(stdoutPipe)
	for scanner.Scan() {
		processLine(scanner.Text())
	}

	waitErr := cmd.Wait()
	close(stopTicker)
	tickerWG.Wait()
	clearLine()

	// Read registered downloaded files
	var savedFiles []string
	if data, err := os.ReadFile(tmpFilePath); err == nil {
		lines := strings.Split(string(data), "\n")
		seen := make(map[string]bool)
		for _, l := range lines {
			l = strings.TrimSpace(l)
			if l != "" && !seen[l] {
				if _, err := os.Stat(l); err == nil {
					savedFiles = append(savedFiles, l)
					seen[l] = true
				}
			}
		}
	}

	if len(savedFiles) > 0 {
		isVideoBase := isOriginalVideo || (!isAudioFormat(formatLower) && !isOriginalAudio)
		coverCache := NewCoverCache()
		coverHTTPClient := &http.Client{Timeout: coverFetchTimeout}
		for _, f := range savedFiles {
			isVideoTrack := isVideoBase || IsVideoContainer(filepath.Ext(f))
			if !cfg.NoTags || (!cfg.NoCover && !isVideoTrack) {
				tm, thumbURL := readYouTubeInfoSidecar(f, isPL, len(savedFiles))
				var cover []byte
				if !isVideoTrack && !cfg.NoCover && thumbURL != "" {
					cover = coverCache.GetOrFetch(binDir, thumbURL, coverHTTPClient, nil)
				}
				_ = EmbedBasicMetadataWithOptions(f, tm, cover, MetadataOptions{
					BinDir:  binDir,
					IsVideo: isVideoTrack,
					NoTags:  cfg.NoTags,
					NoCover: cfg.NoCover || isVideoTrack,
				})
			}
			cleanupIntermediateFiles(f)
		}
	}

	if isVerificationEnabled(cfg) && len(savedFiles) > 0 {
		items := make([]VerifyItem, 0, len(savedFiles))
		for idx, f := range savedFiles {
			_, meta, pErr := ProbeMediaInfo(binDir, f)
			if pErr != nil || meta.Title == "" {
				inferred := inferMetaFromFilename(f)
				if meta.Title == "" {
					meta.Title = inferred.Title
				}
				if meta.Artist == "" {
					meta.Artist = inferred.Artist
				}
			}
			meta.Extension = filepath.Ext(f)
			if isPL && meta.TrackNumber == 0 {
				meta.TrackNumber = idx + 1
			}
			items = append(items, VerifyItem{
				Path:       f,
				Expected:   meta,
				RenameOpts: namingOpts,
			})
		}
		savedFiles = VerifyAndCorrectBatch(cfg, binDir, items)
	}

	if waitErr != nil {
		if len(savedFiles) > 0 {
			logWarn(fmt.Sprintf("partial: %d file(s) saved", len(savedFiles)))
		}
		return savedFiles, waitErr
	}

	return savedFiles, nil
}

// runDownloadMulti resolves direct URLs via yt-dlp --dump-json, then fetches bytes using
// ChunkDownloader (N parallel range requests). Falls back to runDownload on any resolution
// failure or segmented (HLS/DASH) stream.
func runDownloadMulti(cfg *Config, binDir, url string) ([]string, error) {
	return runDownloadMultiResolved(cfg, binDir, url, nil)
}

func isSegmentedProtocol(proto, rawURL string) bool {
	p := strings.ToLower(proto)
	if strings.Contains(p, "m3u8") || strings.Contains(p, "dash") {
		return true
	}
	base := strings.ToLower(strings.SplitN(rawURL, "?", 2)[0])
	return strings.HasSuffix(base, ".m3u8") || strings.HasSuffix(base, ".mpd")
}

// runDownloadMultiResolved resolves metadata and direct URLs in a single yt-dlp --dump-json call,
// notifies onResolved with track metadata before downloading, and uses a shared HTTP client.
func runDownloadMultiResolved(cfg *Config, binDir, url string, onResolved func(*ResolveInfo)) ([]string, error) {
	ytDlp := resolveToolBinary(binDir, ytDlpBinaryName())
	ffmpegBin := resolveToolBinary(binDir, ffmpegBinaryName())

	isPL := checkIsPlaylist(binDir, url, cfg.Verbose)

	namingOpts := cfg.NamingOpts
	namingOpts.IsPlaylist = isPL

	// Build dump-json args mirroring the format flags from runDownload.
	dumpArgs := []string{
		"--dump-json",
		"--no-warnings",
		"--ffmpeg-location", resolveFFmpegLocation(binDir),
		"--output-na-placeholder", "",
	}
	if isPL {
		dumpArgs = append(dumpArgs, "--yes-playlist")
	} else {
		dumpArgs = append(dumpArgs, "--no-playlist")
	}

	formatLower := strings.ToLower(cfg.Format)
	isOriginalVideo := formatLower == "bestvideo+bestaudio/best"
	isOriginalAudio := formatLower == "bestaudio/best"
	switch {
	case isOriginalVideo:
		dumpArgs = append(dumpArgs, "-f", "bestvideo+bestaudio/best")
	case isOriginalAudio:
		dumpArgs = append(dumpArgs, "-f", "bestaudio/best")
	case isAudioFormat(formatLower):
		dumpArgs = append(dumpArgs, "-f", "bestaudio/best")
	default:
		formatStr := buildVideoFormatString(formatLower, cfg.Quality)
		dumpArgs = append(dumpArgs, "-f", formatStr)
	}
	dumpArgs = append(dumpArgs, url)

	if cfg.Verbose {
		logTool(fmt.Sprintf("(multi) %s %s", ytDlp, strings.Join(dumpArgs, " ")))
	}

	cmd := exec.Command(ytDlp, dumpArgs...)
	var dumpStderr bytes.Buffer
	cmd.Stderr = &dumpStderr
	out, err := cmd.Output()
	if err != nil {
		if cfg.Verbose {
			logWarn(fmt.Sprintf("dump-json failed (%v) — falling back to yt-dlp download\n%s", err, strings.TrimSpace(dumpStderr.String())))
		} else {
			logWarn("multithread resolve failed — falling back to standard download")
		}
		return runDownload(cfg, binDir, url)
	}

	type ytFormat = YTDlpFormat
	type ytInfo = YTDlpInfo

	var infos []ytInfo
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || !strings.HasPrefix(line, "{") {
			continue
		}
		var info ytInfo
		if jsonErr := json.Unmarshal([]byte(line), &info); jsonErr != nil {
			if cfg.Verbose {
				logWarn(fmt.Sprintf("skipping malformed JSON line: %v", jsonErr))
			}
			continue
		}
		infos = append(infos, info)
	}

	if len(infos) == 0 {
		logWarn("dump-json returned no entries — falling back to standard download")
		return runDownload(cfg, binDir, url)
	}

	if onResolved != nil {
		first := infos[0]
		ch := first.Uploader
		if ch == "" {
			ch = first.Channel
		}
		onResolved(&ResolveInfo{
			Title:         first.Title,
			Duration:      first.DurationString,
			Channel:       ch,
			PlaylistTitle: first.PlaylistTitle,
		})
	}

	if cfg.Verbose {
		logSub(fmt.Sprintf("resolved %d entr(ies) via dump-json", len(infos)))
	}

	if cfg.DryRun {
		for _, info := range infos {
			logSubKV("dry-run(multi)", fmt.Sprintf("title=%q ext=%s formats=%d", info.Title, info.Ext, len(info.RequestedFormats)))
		}
		return nil, nil
	}

	conns := cfg.Connections
	if conns <= 0 {
		conns = 8
	}
	minSplit := cfg.MinSplitSize
	if minSplit <= 0 {
		minSplit = 10 * 1024 * 1024
	}
	httpClient := NewChunkHTTPClient(conns)

	var spinnerIdx int32
	var lastPct float64 = -1
	var lastStatus string
	lastStatus = "fetching media…"

	stopTicker := make(chan struct{})
	var tickerWG sync.WaitGroup
	if isTerminalStdout && !cfg.Verbose {
		tickerWG.Add(1)
		go func() {
			defer tickerWG.Done()
			ticker := time.NewTicker(100 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-stopTicker:
					return
				case <-ticker.C:
					idx := atomic.AddInt32(&spinnerIdx, 1)
					drawProgressBar(int(idx), lastPct, "", "", lastStatus)
				}
			}
		}()
	}

	var allSaved []string
	var pendingVerify []VerifyItem
	verifyEnabled := isVerificationEnabled(cfg)
	isVideoBase := isOriginalVideo || (!isAudioFormat(formatLower) && !isOriginalAudio)
	coverCache := NewCoverCache()
	coverHTTPClient := &http.Client{Timeout: coverFetchTimeout}
	var dlErr error

	for idx, info := range infos {
		// Build output path using our naming engine — same logic as runDownload.
		artist := info.Uploader
		if artist == "" {
			artist = info.Channel
		}
		ext := info.Ext
		if ext == "" {
			ext = "mp4"
		}
		// For audio formats we'll transcode later; output with native ext first.
		meta := FileMeta{
			Title:       info.Title,
			Artist:      artist,
			Album:       info.Album,
			TrackNumber: info.PlaylistIndex,
			Extension:   "." + ext,
		}
		opts := namingOpts
		if !isPL {
			opts.IncludeNumbering = false
		}
		baseName, namerErr := generateFilename(meta, opts)
		if namerErr != nil && cfg.Verbose {
			logWarn(fmt.Sprintf("namer: %v — using fallback name", namerErr))
		}
		outDir := cfg.OutputDir
		if isPL && info.PlaylistTitle != "" {
			outDir = filepath.Join(outDir, sanitizeBaseName(info.PlaylistTitle))
		}
		_ = os.MkdirAll(outDir, 0755)
		outFilename := filepath.Join(outDir, baseName)

		if cfg.Verbose {
			logSub(fmt.Sprintf("[%d/%d] %s → %s", idx+1, len(infos), info.Title, outFilename))
		}

		ctx := context.Background()

		// Identify video and audio streams from requested_formats.
		// requested_formats may have vcodec="none" for audio-only or acodec="none" for video-only.
		var vidFmt, audFmt *ytFormat
		for i := range info.RequestedFormats {
			f := &info.RequestedFormats[i]
			isVideoOnly := f.Vcodec != "" && f.Vcodec != "none" && (f.Acodec == "none" || f.Acodec == "")
			isAudioOnly := f.Acodec != "" && f.Acodec != "none" && (f.Vcodec == "none" || f.Vcodec == "")
			if isVideoOnly && vidFmt == nil {
				vidFmt = f
			} else if isAudioOnly && audFmt == nil {
				audFmt = f
			}
		}
		// Fallback: if vcodec/acodec metadata absent, use positional assignment.
		if vidFmt == nil && audFmt == nil && len(info.RequestedFormats) >= 2 {
			vidFmt = &info.RequestedFormats[0]
			audFmt = &info.RequestedFormats[1]
		}

		if vidFmt != nil && audFmt != nil {
			if isSegmentedProtocol(vidFmt.Protocol, vidFmt.URL) || isSegmentedProtocol(audFmt.Protocol, audFmt.URL) {
				close(stopTicker)
				tickerWG.Wait()
				clearLine()
				if cfg.Verbose {
					logWarn("segmented stream (HLS/DASH) detected — falling back to yt-dlp")
				}
				return runDownload(cfg, binDir, url)
			}
			// Two-stream: download video + audio concurrently, then mux.
			vidSize := vidFmt.Filesize
			if vidSize <= 0 {
				vidSize = vidFmt.FilesizeApprox
			}
			audSize := audFmt.Filesize
			if audSize <= 0 {
				audSize = audFmt.FilesizeApprox
			}

			// Use a stem derived from the final output name so temp files sit next to it.
			stem := strings.TrimSuffix(outFilename, filepath.Ext(outFilename))
			vidPath := stem + ".video.part"
			audPath := stem + ".audio.part"

			if cfg.Verbose {
				logSub(fmt.Sprintf("  video: %s (%.1f MiB)", vidFmt.URL[:min(80, len(vidFmt.URL))], float64(vidSize)/1024/1024))
				logSub(fmt.Sprintf("  audio: %s (%.1f MiB)", audFmt.URL[:min(80, len(audFmt.URL))], float64(audSize)/1024/1024))
			}

			var vidDone, audDone atomic.Int64
			lastStatus = "downloading streams…"
			stopProgress := make(chan struct{})
			go func() {
				total := vidSize + audSize
				if total <= 0 {
					return
				}
				t := time.NewTicker(200 * time.Millisecond)
				defer t.Stop()
				for {
					select {
					case <-stopProgress:
						return
					case <-t.C:
						done := vidDone.Load() + audDone.Load()
						lastPct = float64(done) / float64(total) * 100
					}
				}
			}()

			vidDL := &ChunkDownloader{
				URL:          vidFmt.URL,
				Headers:      vidFmt.HTTPHeaders,
				Connections:  conns,
				MinChunkSize: minSplit,
				Client:       httpClient,
			}
			audDL := &ChunkDownloader{
				URL:          audFmt.URL,
				Headers:      audFmt.HTTPHeaders,
				Connections:  conns,
				MinChunkSize: minSplit,
				Client:       httpClient,
			}

			eg, egCtx := errgroup.WithContext(ctx)
			eg.Go(func() error {
				return vidDL.Download(egCtx, vidPath, func(done, _ int64) { vidDone.Store(done) })
			})
			eg.Go(func() error {
				return audDL.Download(egCtx, audPath, func(done, _ int64) { audDone.Store(done) })
			})

			streamErr := eg.Wait()
			close(stopProgress)
			if cfg.Verbose {
				logSub(fmt.Sprintf("  engine(video): stage=%s ranged=%v retries=%d fallback=%v",
					vidDL.LastStats.Stage, vidDL.LastStats.UsedRange, vidDL.LastStats.Retries, vidDL.LastStats.FallbackTriggered))
				logSub(fmt.Sprintf("  engine(audio): stage=%s ranged=%v retries=%d fallback=%v",
					audDL.LastStats.Stage, audDL.LastStats.UsedRange, audDL.LastStats.Retries, audDL.LastStats.FallbackTriggered))
			}

			if streamErr != nil {
				os.Remove(vidPath)
				os.Remove(audPath)
				if cfg.Verbose {
					logErr(fmt.Sprintf("stream download failed: %v", streamErr))
				}
				dlErr = streamErr
				break
			}

			if cfg.Verbose {
				logSub(fmt.Sprintf("muxing with ffmpeg: %s + %s → %s", filepath.Base(vidPath), filepath.Base(audPath), filepath.Base(outFilename)))
			}

			lastStatus = "merging streams…"
			muxOut := outFilename
			var muxStderr bytes.Buffer
			muxCmd := exec.Command(ffmpegBin, "-y", "-i", vidPath, "-i", audPath, "-c", "copy", muxOut)
			muxCmd.Stderr = &muxStderr
			if muxErr := muxCmd.Run(); muxErr != nil {
				os.Remove(vidPath)
				os.Remove(audPath)
				errMsg := strings.TrimSpace(muxStderr.String())
				if cfg.Verbose {
					logErr(fmt.Sprintf("ffmpeg mux failed: %v\n%s", muxErr, errMsg))
				} else {
					logErr(fmt.Sprintf("ffmpeg mux failed: %v", muxErr))
				}
				dlErr = fmt.Errorf("ffmpeg mux failed: %w", muxErr)
				break
			}
			os.Remove(vidPath)
			os.Remove(audPath)

			if cfg.Verbose {
				logOK(fmt.Sprintf("mux complete: %s", filepath.Base(muxOut)))
			}

			if isAudioFormat(formatLower) {
				lastStatus = "extracting audio…"
				if converted, tErr := transcodeAudio(binDir, muxOut, formatLower); tErr == nil {
					muxOut = converted
					if cfg.Verbose {
						logOK(fmt.Sprintf("transcoded to %s", filepath.Base(muxOut)))
					}
				} else if cfg.Verbose {
					logWarn(fmt.Sprintf("transcode failed: %v", tErr))
				}
			}

			isVideoTrack := isVideoBase || IsVideoContainer(filepath.Ext(muxOut))
			if !cfg.NoTags || (!cfg.NoCover && !isVideoTrack) {
				lastStatus = "embedding metadata…"
				tm, thumbURL := extractYouTubeTrackMeta(info, isPL, len(infos))
				var cover []byte
				if !isVideoTrack && !cfg.NoCover && thumbURL != "" {
					cover = coverCache.GetOrFetch(binDir, thumbURL, coverHTTPClient, nil)
				}
				_ = EmbedBasicMetadataWithOptions(muxOut, tm, cover, MetadataOptions{
					BinDir:  binDir,
					IsVideo: isVideoTrack,
					NoTags:  cfg.NoTags,
					NoCover: cfg.NoCover || isVideoTrack,
				})
			}

			lastPct = 100
			cleanupIntermediateFiles(muxOut)
			allSaved = append(allSaved, muxOut)
			if verifyEnabled {
				expectedMeta := meta
				expectedMeta.Extension = filepath.Ext(muxOut)
				pendingVerify = append(pendingVerify, VerifyItem{
					Path:       muxOut,
					Expected:   expectedMeta,
					RenameOpts: opts,
				})
			}
			if cfg.Verbose {
				logOK(fmt.Sprintf("saved: %s", filepath.Base(muxOut)))
			}
		} else {
			// Single stream (audio-only or pre-merged).
			streamURL := info.URL
			streamProto := info.Protocol
			headers := info.HTTPHeaders
			filesize := info.Filesize
			if filesize <= 0 {
				filesize = info.FilesizeApprox
			}
			if len(info.RequestedFormats) == 1 {
				f := &info.RequestedFormats[0]
				streamURL = f.URL
				streamProto = f.Protocol
				headers = f.HTTPHeaders
				fs := f.Filesize
				if fs <= 0 {
					fs = f.FilesizeApprox
				}
				if fs > 0 {
					filesize = fs
				}
			}

			if isSegmentedProtocol(streamProto, streamURL) {
				close(stopTicker)
				tickerWG.Wait()
				clearLine()
				if cfg.Verbose {
					logWarn("segmented stream (HLS/DASH) detected — falling back to yt-dlp")
				}
				return runDownload(cfg, binDir, url)
			}

			if cfg.Verbose {
				logSub(fmt.Sprintf("  url: %s", streamURL[:min(100, len(streamURL))]))
				logSub(fmt.Sprintf("  size: %.1f MiB", float64(filesize)/1024/1024))
				logSub(fmt.Sprintf("  dest: %s", outFilename))
			}

			lastStatus = "downloading…"
			dl := &ChunkDownloader{
				URL:          streamURL,
				Headers:      headers,
				Connections:  conns,
				MinChunkSize: minSplit,
				Client:       httpClient,
			}

			dlCtxErr := dl.Download(ctx, outFilename, func(done, tot int64) {
				if tot > 0 {
					lastPct = float64(done) / float64(tot) * 100
				}
			})
			if cfg.Verbose {
				logSub(fmt.Sprintf("  engine(single): stage=%s ranged=%v retries=%d fallback=%v",
					dl.LastStats.Stage, dl.LastStats.UsedRange, dl.LastStats.Retries, dl.LastStats.FallbackTriggered))
			}
			if dlCtxErr != nil {
				if cfg.Verbose {
					logErr(fmt.Sprintf("download failed: %v", dlCtxErr))
				}
				dlErr = dlCtxErr
				break
			}

			if isAudioFormat(formatLower) {
				lastStatus = "extracting audio…"
				if converted, tErr := transcodeAudio(binDir, outFilename, formatLower); tErr == nil {
					outFilename = converted
					if cfg.Verbose {
						logOK(fmt.Sprintf("transcoded to %s", filepath.Base(outFilename)))
					}
				} else if cfg.Verbose {
					logWarn(fmt.Sprintf("transcode failed: %v", tErr))
				}
			}

			isVideoTrack := isVideoBase || IsVideoContainer(filepath.Ext(outFilename))
			if !cfg.NoTags || (!cfg.NoCover && !isVideoTrack) {
				lastStatus = "embedding metadata…"
				tm, thumbURL := extractYouTubeTrackMeta(info, isPL, len(infos))
				var cover []byte
				if !isVideoTrack && !cfg.NoCover && thumbURL != "" {
					cover = coverCache.GetOrFetch(binDir, thumbURL, coverHTTPClient, nil)
				}
				_ = EmbedBasicMetadataWithOptions(outFilename, tm, cover, MetadataOptions{
					BinDir:  binDir,
					IsVideo: isVideoTrack,
					NoTags:  cfg.NoTags,
					NoCover: cfg.NoCover || isVideoTrack,
				})
			}

			lastPct = 100
			cleanupIntermediateFiles(outFilename)
			allSaved = append(allSaved, outFilename)
			if verifyEnabled {
				expectedMeta := meta
				expectedMeta.Extension = filepath.Ext(outFilename)
				pendingVerify = append(pendingVerify, VerifyItem{
					Path:       outFilename,
					Expected:   expectedMeta,
					RenameOpts: opts,
				})
			}
			if cfg.Verbose {
				logOK(fmt.Sprintf("saved: %s", filepath.Base(outFilename)))
			}
		}
	}

	close(stopTicker)
	tickerWG.Wait()
	clearLine()

	if verifyEnabled && len(pendingVerify) > 0 {
		verifiedPaths := VerifyAndCorrectBatch(cfg, binDir, pendingVerify)
		pathMap := make(map[string]string, len(pendingVerify))
		for i, item := range pendingVerify {
			pathMap[item.Path] = verifiedPaths[i]
		}
		for i, p := range allSaved {
			if updated, ok := pathMap[p]; ok {
				allSaved[i] = updated
			}
		}
	}

	if dlErr != nil {
		if len(allSaved) > 0 {
			logWarn(fmt.Sprintf("partial: %d file(s) saved", len(allSaved)))
		}
		return allSaved, dlErr
	}
	return allSaved, nil
}

// min returns the smaller of two ints (Go 1.21+ has builtin min, kept for clarity).
func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// YTDlpFormat captures format metadata emitted by yt-dlp JSON.
type YTDlpFormat struct {
	URL            string            `json:"url"`
	Ext            string            `json:"ext"`
	Protocol       string            `json:"protocol"`
	Vcodec         string            `json:"vcodec"`
	Acodec         string            `json:"acodec"`
	Filesize       int64             `json:"filesize"`
	FilesizeApprox int64             `json:"filesize_approx"`
	HTTPHeaders    map[string]string `json:"http_headers"`
}

type YTDlpThumbnail struct {
	URL        string  `json:"url"`
	Width      int     `json:"width"`
	Height     int     `json:"height"`
	Preference float64 `json:"preference"`
}

// YTDlpInfo captures single-item or playlist entry metadata emitted by yt-dlp JSON.
type YTDlpInfo struct {
	URL              string            `json:"url"`
	Ext              string            `json:"ext"`
	Protocol         string            `json:"protocol"`
	Title            string            `json:"title"`
	Track            string            `json:"track"`
	Artist           string            `json:"artist"`
	Artists          []string          `json:"artists"`
	AlbumArtist      string            `json:"album_artist"`
	AlbumArtists     []string          `json:"album_artists"`
	DurationString   string            `json:"duration_string"`
	Uploader         string            `json:"uploader"`
	Channel          string            `json:"channel"`
	Album            string            `json:"album"`
	TrackNumber      int               `json:"track_number"`
	DiscNumber       int               `json:"disc_number"`
	ReleaseDate      string            `json:"release_date"`
	ReleaseYear      int               `json:"release_year"`
	UploadDate       string            `json:"upload_date"`
	Genre            string            `json:"genre"`
	Categories       []string          `json:"categories"`
	Thumbnail        string            `json:"thumbnail"`
	Thumbnails       []YTDlpThumbnail  `json:"thumbnails"`
	PlaylistIndex    int               `json:"playlist_index"`
	PlaylistCount    int               `json:"playlist_count"`
	NEntries         int               `json:"n_entries"`
	PlaylistTitle    string            `json:"playlist_title"`
	Filesize         int64             `json:"filesize"`
	FilesizeApprox   int64             `json:"filesize_approx"`
	HTTPHeaders      map[string]string `json:"http_headers"`
	RequestedFormats []YTDlpFormat     `json:"requested_formats"`
}

func joinNonEmptyStrings(items []string, sep string) string {
	var clean []string
	for _, s := range items {
		if t := strings.TrimSpace(s); t != "" {
			clean = append(clean, t)
		}
	}
	return strings.Join(clean, sep)
}

func pickYTDlpThumbnail(info YTDlpInfo) string {
	if u := strings.TrimSpace(info.Thumbnail); u != "" {
		return u
	}
	var bestURL string
	bestScore := -1.0
	for _, th := range info.Thumbnails {
		u := strings.TrimSpace(th.URL)
		if u == "" {
			continue
		}
		score := float64(th.Width*th.Height) + th.Preference
		if score >= bestScore {
			bestScore = score
			bestURL = u
		}
	}
	return bestURL
}

// extractYouTubeTrackMeta converts yt-dlp JSON into TrackMeta + thumbnail URL.
// Uses track/artist/album/release_date when present, falls back to title/uploader/upload_date,
// and never invents an album for plain videos.
func extractYouTubeTrackMeta(info YTDlpInfo, isPlaylist bool, totalPlaylistTracks int) (TrackMeta, string) {
	title := firstNonEmpty(info.Track, info.Title)
	artist := firstNonEmpty(info.Artist, joinNonEmptyStrings(info.Artists, ", "), info.Uploader, info.Channel)
	albumArtist := firstNonEmpty(info.AlbumArtist, joinNonEmptyStrings(info.AlbumArtists, ", "))
	album := strings.TrimSpace(info.Album)
	if album != "" && albumArtist == "" {
		albumArtist = artist
	}

	trackNum := info.TrackNumber
	totalTracks := 0
	if isPlaylist {
		if trackNum <= 0 {
			trackNum = info.PlaylistIndex
		}
		totalTracks = info.PlaylistCount
		if totalTracks <= 0 {
			totalTracks = info.NEntries
		}
		if totalTracks <= 0 {
			totalTracks = totalPlaylistTracks
		}
	}

	dateStr := NormalizeDateTag(info.ReleaseDate)
	if dateStr == "" && info.ReleaseYear > 0 {
		dateStr = strconv.Itoa(info.ReleaseYear)
	}
	if dateStr == "" {
		dateStr = NormalizeDateTag(info.UploadDate)
	}

	genre := strings.TrimSpace(info.Genre)
	if genre == "" && len(info.Categories) > 0 {
		genre = strings.TrimSpace(info.Categories[0])
	}

	return TrackMeta{
		Title:       title,
		Artist:      artist,
		Album:       album,
		AlbumArtist: albumArtist,
		TrackNumber: trackNum,
		TotalTracks: totalTracks,
		DiscNumber:  info.DiscNumber,
		Date:        dateStr,
		Genre:       genre,
	}, pickYTDlpThumbnail(info)
}

// ParseYTDlpInfoJSON parses a yt-dlp JSON object into YTDlpInfo.
func ParseYTDlpInfoJSON(raw []byte) (*YTDlpInfo, error) {
	var info YTDlpInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		return nil, err
	}
	return &info, nil
}

func readYouTubeInfoSidecar(mediaPath string, isPlaylist bool, totalPlaylistTracks int) (TrackMeta, string) {
	infoPath := strings.TrimSuffix(mediaPath, filepath.Ext(mediaPath)) + ".info.json"
	if data, err := os.ReadFile(infoPath); err == nil {
		if info, jErr := ParseYTDlpInfoJSON(data); jErr == nil {
			return extractYouTubeTrackMeta(*info, isPlaylist, totalPlaylistTracks)
		}
	}
	inferred := inferMetaFromFilename(mediaPath)
	return trackMetaFromFileMeta(inferred), ""
}

var (
	CheckIsPlaylist          = checkIsPlaylist
	ResolveMedia             = resolveMedia
	BuildYtdlpOutputTemplate = buildYtdlpOutputTemplate
	CleanupIntermediateFiles = cleanupIntermediateFiles
	IsSegmentedProtocol      = isSegmentedProtocol
	RunDownload              = runDownload
	RunDownloadMulti         = runDownloadMulti
	RunDownloadMultiResolved = runDownloadMultiResolved
	ExtractYouTubeTrackMeta  = extractYouTubeTrackMeta
)
