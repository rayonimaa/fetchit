package modules

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	maxCoverDimension = 1400
	coverFetchTimeout = 10 * time.Second
	metaFFmpegTimeout = 45 * time.Second
)

// TrackMeta holds basic audio/video metadata tags to embed via FFmpeg.
type TrackMeta struct {
	Title       string
	Artist      string
	Album       string
	AlbumArtist string
	TrackNumber int
	TotalTracks int
	DiscNumber  int
	Date        string
	Genre       string
}

// HasTags reports whether any metadata field in TrackMeta is populated.
func (m TrackMeta) HasTags() bool {
	return strings.TrimSpace(m.Title) != "" ||
		strings.TrimSpace(m.Artist) != "" ||
		strings.TrimSpace(m.Album) != "" ||
		strings.TrimSpace(m.AlbumArtist) != "" ||
		m.TrackNumber > 0 ||
		m.DiscNumber > 0 ||
		strings.TrimSpace(m.Date) != "" ||
		strings.TrimSpace(m.Genre) != ""
}

// MetadataOptions configures EmbedBasicMetadataWithOptions behavior.
type MetadataOptions struct {
	BinDir  string
	IsVideo bool
	NoTags  bool
	NoCover bool
}

// ContainerTagMode defines how a container accepts metadata and cover art.
type ContainerTagMode int

const (
	// TagModeAttachedPic supports -map 0:a -map 1:v -disposition:v:0 attached_pic (mp3, m4a, flac).
	TagModeAttachedPic ContainerTagMode = iota
	// TagModeVorbisPicture supports Vorbis comments + METADATA_BLOCK_PICTURE via ffmetadata (ogg, opus).
	TagModeVorbisPicture
	// TagModeTagsOnlyAudio writes audio container text tags without an attached cover stream (wav, webm, aac).
	TagModeTagsOnlyAudio
	// TagModeVideoTagsOnly preserves all video/audio/subtitle streams (-map 0) and writes text tags only.
	TagModeVideoTagsOnly
)

// IsVideoContainer reports whether the file extension identifies a video container.
func IsVideoContainer(ext string) bool {
	switch strings.ToLower(strings.TrimSpace(ext)) {
	case ".mp4", ".mkv", ".mov", ".m4v", ".avi", ".ts", ".flv", ".wmv":
		return true
	default:
		return false
	}
}

// ClassifyContainer chooses the safe FFmpeg stream and tag strategy for a file extension.
func ClassifyContainer(ext string, isVideo bool) ContainerTagMode {
	lower := strings.ToLower(strings.TrimSpace(ext))
	if isVideo || IsVideoContainer(lower) {
		return TagModeVideoTagsOnly
	}
	switch lower {
	case ".mp3", ".m4a", ".flac":
		return TagModeAttachedPic
	case ".ogg", ".opus":
		return TagModeVorbisPicture
	default:
		return TagModeTagsOnlyAudio
	}
}

// MetaTempPath returns the temporary output path in the same directory preserving ext.
func MetaTempPath(filePath string) string {
	ext := filepath.Ext(filePath)
	return strings.TrimSuffix(filePath, ext) + ".meta.tmp" + ext
}

// FormatTrackTag formats track number and optional total tracks (e.g. "3/12" or "3").
func FormatTrackTag(trackNum, totalTracks int) string {
	if trackNum <= 0 {
		return ""
	}
	if totalTracks > 0 {
		return fmt.Sprintf("%d/%d", trackNum, totalTracks)
	}
	return strconv.Itoa(trackNum)
}

// NormalizeDateTag normalizes timestamps/YYYYMMDD strings into YYYY-MM-DD or YYYY.
func NormalizeDateTag(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// ISO timestamp like "1987-11-12T00:00:00Z"
	if len(s) >= 10 && s[4] == '-' && s[7] == '-' {
		return s[:10]
	}
	// Compact YYYYMMDD (8 ASCII digits)
	if len(s) == 8 && isAllDigits(s) {
		return s[:4] + "-" + s[4:6] + "-" + s[6:8]
	}
	// YYYY-MM
	if len(s) == 7 && s[4] == '-' {
		return s
	}
	// Bare YYYY
	if len(s) >= 4 && isAllDigits(s[:4]) && (len(s) == 4 || !unicode.IsDigit(rune(s[4]))) {
		return s[:4]
	}
	return s
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func (m TrackMeta) metadataPairs() [][2]string {
	var pairs [][2]string
	add := func(k, v string) {
		if t := strings.TrimSpace(v); t != "" {
			pairs = append(pairs, [2]string{k, t})
		}
	}
	add("title", m.Title)
	add("artist", m.Artist)
	add("album", m.Album)
	add("album_artist", m.AlbumArtist)
	add("track", FormatTrackTag(m.TrackNumber, m.TotalTracks))
	if m.DiscNumber > 0 {
		add("disc", strconv.Itoa(m.DiscNumber))
	}
	add("date", NormalizeDateTag(m.Date))
	add("genre", m.Genre)
	return pairs
}

// PlanMetadataFFmpegArgs constructs FFmpeg CLI arguments for metadata/cover embedding.
// Callers supply coverPath when using TagModeAttachedPic, or ffmetaPath when using
// TagModeVorbisPicture with METADATA_BLOCK_PICTURE. Leaving both empty selects tags-only (-map 0).
func PlanMetadataFFmpegArgs(filePath, coverPath, ffmetaPath, tmpOut string, meta TrackMeta, opts MetadataOptions) []string {
	ext := strings.ToLower(filepath.Ext(filePath))
	mode := ClassifyContainer(ext, opts.IsVideo)

	args := []string{
		"-hide_banner",
		"-loglevel", "error",
		"-y",
		"-i", filePath,
	}

	embedStreamCover := mode == TagModeAttachedPic && !opts.NoCover && coverPath != ""
	embedVorbisCover := mode == TagModeVorbisPicture && !opts.NoCover && ffmetaPath != ""

	switch {
	case embedStreamCover:
		args = append(args,
			"-i", coverPath,
			"-map", "0:a",
			"-map", "1:v",
			"-c", "copy",
			"-map_metadata", "0",
			"-disposition:v:0", "attached_pic",
		)
		if ext == ".mp3" {
			args = append(args,
				"-id3v2_version", "3",
				"-metadata:s:v", "title=Album cover",
				"-metadata:s:v", "comment=Cover (front)",
			)
		}
	case embedVorbisCover:
		args = append(args,
			"-f", "ffmetadata",
			"-i", ffmetaPath,
			"-map", "0:a",
			"-c", "copy",
			"-map_metadata", "0",
			"-map_metadata:s:a:0", "1",
		)
	default:
		args = append(args,
			"-map", "0",
			"-c", "copy",
			"-map_metadata", "0",
		)
		if ext == ".mp3" {
			args = append(args, "-id3v2_version", "3")
		}
	}

	if !opts.NoTags {
		metaFlag := "-metadata"
		if mode == TagModeVorbisPicture {
			metaFlag = "-metadata:s:a:0"
		}
		for _, kv := range meta.metadataPairs() {
			args = append(args, metaFlag, kv[0]+"="+kv[1])
		}
	}

	args = append(args, tmpOut)
	return args
}

// InspectCoverArt checks image format and dimensions using Go stdlib image decoders.
// Returns convert=false only when data is JPEG or PNG with dimensions <= 1400x1400.
func InspectCoverArt(data []byte) (format string, width int, height int, needsConvert bool) {
	if len(data) == 0 {
		return "", 0, 0, false
	}
	cfg, fmtName, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return "", 0, 0, true
	}
	if (fmtName == "jpeg" || fmtName == "png") &&
		cfg.Width > 0 && cfg.Height > 0 &&
		cfg.Width <= maxCoverDimension && cfg.Height <= maxCoverDimension {
		return fmtName, cfg.Width, cfg.Height, false
	}
	return fmtName, cfg.Width, cfg.Height, true
}

func coverExtForFormat(fmtName string) string {
	switch strings.ToLower(fmtName) {
	case "png":
		return ".png"
	default:
		return ".jpg"
	}
}

// CoverScaleFilter returns the FFmpeg -vf scale expression capping dimensions at 1400px without upscaling.
func CoverScaleFilter() string {
	return fmt.Sprintf("scale='if(gte(iw,ih),min(%d,iw),-2)':'if(gte(iw,ih),-2,min(%d,ih))'", maxCoverDimension, maxCoverDimension)
}

// PrepareCoverArt returns cover bytes ready for embedding (JPEG or PNG, <= 1400px).
// JPEG/PNG within size limits are returned untouched; WebP/other/oversized images are converted via FFmpeg.
func PrepareCoverArt(binDir string, data []byte) ([]byte, string, error) {
	if len(data) == 0 {
		return nil, "", nil
	}
	fmtName, _, _, convert := InspectCoverArt(data)
	if !convert {
		return data, coverExtForFormat(fmtName), nil
	}

	inFile, err := os.CreateTemp("", "fetchit-cover-in-*.img")
	if err != nil {
		return nil, "", err
	}
	inPath := inFile.Name()
	_, wErr := inFile.Write(data)
	cErr := inFile.Close()
	defer os.Remove(inPath)
	if wErr != nil {
		return nil, "", wErr
	}
	if cErr != nil {
		return nil, "", cErr
	}

	outPath := inPath + ".jpg"
	defer os.Remove(outPath)

	ffmpegBin := resolveFFmpegBinary(binDir)
	ctx, cancel := context.WithTimeout(context.Background(), coverFetchTimeout)
	defer cancel()

	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, ffmpegBin,
		"-hide_banner",
		"-loglevel", "error",
		"-y",
		"-i", inPath,
		"-vf", CoverScaleFilter(),
		"-frames:v", "1",
		"-q:v", "2",
		outPath,
	)
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, "", fmt.Errorf("cover conversion failed: %s", msg)
	}

	outBytes, err := os.ReadFile(outPath)
	if err != nil {
		return nil, "", err
	}
	if len(outBytes) == 0 {
		return nil, "", errors.New("cover conversion produced empty output")
	}
	return outBytes, ".jpg", nil
}

// BuildVorbisPictureBlockBase64 encodes JPEG/PNG bytes as a base64 RFC 7845 / FLAC METADATA_BLOCK_PICTURE.
func BuildVorbisPictureBlockBase64(cover []byte) (string, error) {
	if len(cover) == 0 {
		return "", errors.New("empty cover art")
	}
	cfg, fmtName, err := image.DecodeConfig(bytes.NewReader(cover))
	if err != nil {
		return "", fmt.Errorf("cannot decode cover dimensions: %w", err)
	}
	var mime string
	switch fmtName {
	case "jpeg":
		mime = "image/jpeg"
	case "png":
		mime = "image/png"
	default:
		return "", fmt.Errorf("unsupported cover image format %q for Vorbis picture block", fmtName)
	}

	const desc = "Cover (front)"
	var buf bytes.Buffer
	buf.Grow(32 + len(mime) + len(desc) + len(cover))

	writeU32 := func(v uint32) {
		_ = binary.Write(&buf, binary.BigEndian, v)
	}

	writeU32(3) // Picture type 3: Cover (front)
	writeU32(uint32(len(mime)))
	buf.WriteString(mime)
	writeU32(uint32(len(desc)))
	buf.WriteString(desc)
	writeU32(uint32(cfg.Width))
	writeU32(uint32(cfg.Height))
	writeU32(24) // Color depth
	writeU32(0)  // Indexed colors (0 for non-indexed)
	writeU32(uint32(len(cover)))
	buf.Write(cover)

	return base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}

func resolveFFmpegBinary(binDir string) string {
	if override := ToolEnvOverride(FFmpegBinaryName(), os.Getenv); override != "" {
		return override
	}
	if binDir == "" {
		if bd, err := GetBinDir(); err == nil {
			binDir = bd
		}
	}
	if loc := ResolveFFmpegLocation(binDir); loc != "" {
		if fi, err := os.Stat(loc); err == nil {
			if !fi.IsDir() {
				return loc
			}
			cand := filepath.Join(loc, FFmpegBinaryName())
			if cfi, cerr := os.Stat(cand); cerr == nil && !cfi.IsDir() {
				return cand
			}
		}
	}
	return ResolveToolBinary(binDir, FFmpegBinaryName())
}

// FetchCoverArt downloads cover artwork with a short timeout (10s). Never fatal: returns nil on error.
func FetchCoverArt(client *http.Client, coverURL string, headers map[string]string) []byte {
	coverURL = strings.TrimSpace(coverURL)
	if coverURL == "" {
		return nil
	}
	if client == nil {
		client = &http.Client{Timeout: coverFetchTimeout}
	}
	ctx, cancel := context.WithTimeout(context.Background(), coverFetchTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, coverURL, nil)
	if err != nil {
		return nil
	}
	hasUA := false
	for k, v := range headers {
		req.Header.Set(k, v)
		if strings.EqualFold(k, "user-agent") {
			hasUA = true
		}
	}
	if !hasUA {
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36")
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, 15<<20))
	if err != nil || len(data) == 0 {
		return nil
	}
	return data
}

// CoverCache downloads and prepares each unique cover URL at most once per batch/album/playlist.
type CoverCache struct {
	mu      sync.Mutex
	entries map[string][]byte
}

// NewCoverCache creates a thread-safe album/playlist cover cache.
func NewCoverCache() *CoverCache {
	return &CoverCache{
		entries: make(map[string][]byte),
	}
}

// GetOrFetch returns prepared JPEG/PNG cover art (<= 1400px) for coverURL, caching misses and hits.
func (c *CoverCache) GetOrFetch(binDir, coverURL string, client *http.Client, headers map[string]string) []byte {
	coverURL = strings.TrimSpace(coverURL)
	if coverURL == "" {
		return nil
	}
	if c != nil {
		c.mu.Lock()
		cached, ok := c.entries[coverURL]
		c.mu.Unlock()
		if ok {
			return cached
		}
	}

	raw := FetchCoverArt(client, coverURL, headers)
	var prepped []byte
	if len(raw) > 0 {
		var err error
		prepped, _, err = PrepareCoverArt(binDir, raw)
		if err != nil {
			logWarn(fmt.Sprintf("cover prep failed (%s): %v — skipping cover", coverURL, err))
			prepped = nil
		}
	}

	if c != nil {
		c.mu.Lock()
		c.entries[coverURL] = prepped
		c.mu.Unlock()
	}
	return prepped
}

// EmbedBasicMetadata embeds metadata tags and optional front cover art into filePath losslessly (-c copy).
func EmbedBasicMetadata(path string, meta TrackMeta, cover []byte) error {
	return EmbedBasicMetadataWithOptions(path, meta, cover, MetadataOptions{})
}

// EmbedBasicMetadataWithOptions embeds metadata tags and optional front cover art using opts.
// Implements container-aware mapping, ID3v2.3 for MP3, Vorbis METADATA_BLOCK_PICTURE for Ogg/Opus,
// video stream preservation, and cover->tags-only->untouched fallback safety.
func EmbedBasicMetadataWithOptions(path string, meta TrackMeta, cover []byte, opts MetadataOptions) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("empty target path")
	}
	if opts.NoTags && opts.NoCover {
		return nil
	}

	ext := strings.ToLower(filepath.Ext(path))
	mode := ClassifyContainer(ext, opts.IsVideo)
	ffmpegBin := resolveFFmpegBinary(opts.BinDir)

	var preppedCover []byte
	var coverExt string
	wantsCover := !opts.NoCover && len(cover) > 0 && (mode == TagModeAttachedPic || mode == TagModeVorbisPicture)
	if !opts.NoCover && len(cover) > 0 && mode == TagModeTagsOnlyAudio {
		logSub(fmt.Sprintf("container %s does not support cover art — writing tags only", ext))
	}
	if wantsCover {
		var prepErr error
		preppedCover, coverExt, prepErr = PrepareCoverArt(opts.BinDir, cover)
		if prepErr != nil {
			logWarn(fmt.Sprintf("cover prep failed for %s: %v — writing tags only", filepath.Base(path), prepErr))
			preppedCover = nil
		}
	}

	hasTagsToWrite := !opts.NoTags && meta.HasTags()
	hasCoverToWrite := len(preppedCover) > 0
	if !hasTagsToWrite && !hasCoverToWrite {
		return nil
	}

	runAttempt := func(coverData []byte) error {
		tmpOut := MetaTempPath(path)
		var coverPath, ffmetaPath string

		if len(coverData) > 0 {
			switch mode {
			case TagModeAttachedPic:
				if coverExt == "" {
					coverExt = ".jpg"
				}
				cf, err := os.CreateTemp("", "fetchit-cover-*"+coverExt)
				if err != nil {
					return err
				}
				coverPath = cf.Name()
				_, wErr := cf.Write(coverData)
				cErr := cf.Close()
				defer os.Remove(coverPath)
				if wErr != nil {
					return wErr
				}
				if cErr != nil {
					return cErr
				}
			case TagModeVorbisPicture:
				b64, err := BuildVorbisPictureBlockBase64(coverData)
				if err != nil {
					return err
				}
				mf, err := os.CreateTemp("", "fetchit-ffmeta-*.txt")
				if err != nil {
					return err
				}
				ffmetaPath = mf.Name()
				_, wErr := io.WriteString(mf, ";FFMETADATA1\nMETADATA_BLOCK_PICTURE="+b64+"\n")
				cErr := mf.Close()
				defer os.Remove(ffmetaPath)
				if wErr != nil {
					return wErr
				}
				if cErr != nil {
					return cErr
				}
			}
		}

		args := PlanMetadataFFmpegArgs(path, coverPath, ffmetaPath, tmpOut, meta, opts)

		ctx, cancel := context.WithTimeout(context.Background(), metaFFmpegTimeout)
		defer cancel()

		var stderr bytes.Buffer
		cmd := exec.CommandContext(ctx, ffmpegBin, args...)
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			_ = os.Remove(tmpOut)
			msg := strings.TrimSpace(stderr.String())
			if msg == "" {
				msg = err.Error()
			}
			return fmt.Errorf("ffmpeg metadata embed failed: %s", msg)
		}

		fi, statErr := os.Stat(tmpOut)
		if statErr != nil || fi.Size() == 0 {
			_ = os.Remove(tmpOut)
			return errors.New("ffmpeg metadata embed produced missing/empty output")
		}

		return replaceFileSafely(tmpOut, path)
	}

	if hasCoverToWrite {
		if err := runAttempt(preppedCover); err != nil {
			logWarn(fmt.Sprintf("cover embed failed for %s (%v) — retrying tags only", filepath.Base(path), err))
			if !hasTagsToWrite {
				return err
			}
			if retryErr := runAttempt(nil); retryErr != nil {
				logWarn(fmt.Sprintf("metadata embed failed for %s: %v (original kept)", filepath.Base(path), retryErr))
				return retryErr
			}
			return nil
		}
		return nil
	}

	if err := runAttempt(nil); err != nil {
		logWarn(fmt.Sprintf("metadata embed failed for %s: %v (original kept)", filepath.Base(path), err))
		return err
	}
	return nil
}

func replaceFileSafely(newFile, targetFile string) error {
	ext := filepath.Ext(targetFile)
	bakPath := strings.TrimSuffix(targetFile, ext) + ".meta.bak" + ext
	_ = os.Remove(bakPath)

	if err := os.Rename(targetFile, bakPath); err != nil {
		_ = os.Remove(newFile)
		return err
	}
	if err := os.Rename(newFile, targetFile); err != nil {
		_ = os.Rename(bakPath, targetFile)
		_ = os.Remove(newFile)
		return err
	}
	_ = os.Remove(bakPath)
	return nil
}

// trackMetaFromFileMeta converts legacy FileMeta to TrackMeta.
func trackMetaFromFileMeta(m FileMeta) TrackMeta {
	return TrackMeta{
		Title:       m.Title,
		Artist:      m.Artist,
		Album:       m.Album,
		TrackNumber: m.TrackNumber,
	}
}
