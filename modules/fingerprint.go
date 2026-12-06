package modules

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/sync/errgroup"
)

const (
	defaultAcoustIDEndpoint = "https://api.acoustid.org/v2/lookup"
	defaultAudDEndpoint     = "https://api.audd.io/"
	acoustIDMinScore        = 0.80
	maxVerifyWorkers        = 3
	maxDurationDeltaSec     = 15
)

// VerifyStatus classifies the outcome of an audio fingerprint verification lookup.
type VerifyStatus string

const (
	VerifyStatusMatched    VerifyStatus = "matched"
	VerifyStatusMismatch   VerifyStatus = "mismatch"
	VerifyStatusUnverified VerifyStatus = "unverified"
)

// VerifyResult captures the identified metadata and decision for an audio file.
type VerifyResult struct {
	Status             VerifyStatus
	Matched            FileMeta
	Confidence         float64
	Backend            string
	MBID               string
	ISRC               string
	MatchedDurationSec int
	Reason             string
}

// FingerprintVerifier verifies a local media file's audio against expected metadata.
type FingerprintVerifier interface {
	Verify(path string, expected FileMeta) (VerifyResult, error)
}

// ---------------------------------------------------------------------------
// Rate limiter (respects AcoustID's 3 req/s cap across a whole batch)
// ---------------------------------------------------------------------------

// RateLimiter paces outbound API calls with a minimum inter-request interval.
type RateLimiter struct {
	mu          sync.Mutex
	nextAllowed time.Time
	minInterval time.Duration
}

// NewRateLimiter creates a RateLimiter enforcing minInterval between requests.
func NewRateLimiter(minInterval time.Duration) *RateLimiter {
	return &RateLimiter{minInterval: minInterval}
}

// Wait blocks until the next request slot is permitted or ctx is cancelled.
func (rl *RateLimiter) Wait(ctx context.Context) error {
	if rl == nil || rl.minInterval <= 0 {
		return nil
	}

	rl.mu.Lock()
	now := time.Now()
	slot := rl.nextAllowed
	if slot.Before(now) {
		slot = now
	}
	rl.nextAllowed = slot.Add(rl.minInterval)
	wait := slot.Sub(now)
	rl.mu.Unlock()

	if wait <= 0 {
		return nil
	}

	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// 350ms minimum gap => <= 2.85 req/s across concurrent workers (under AcoustID's 3 req/s limit).
var defaultAcoustIDLimiter = NewRateLimiter(350 * time.Millisecond)

// ---------------------------------------------------------------------------
// Text Normalization & Fuzzy Scoring
// ---------------------------------------------------------------------------

var youtubeNoisePhrases = []string{
	"official music video",
	"official lyric video",
	"official audio",
	"official video",
	"official visualizer",
	"lyric video",
	"music video",
	"audio only",
	"4k remaster",
	"hd remaster",
	"remastered",
	"visualizer",
	"lyrics",
}

var versionKeywords = []string{
	"live",
	"cover",
	"remix",
	"acoustic",
	"instrumental",
	"karaoke",
	"slowed",
	"nightcore",
	"sped up",
	"unplugged",
	"demo",
}

// NormalizeTrackText lowercases text, strips common YouTube upload boilerplate,
// and collapses punctuation into single spaces for fuzzy matching.
func NormalizeTrackText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	lastSpace := true
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			lastSpace = false
		} else if !lastSpace {
			b.WriteByte(' ')
			lastSpace = true
		}
	}
	clean := strings.TrimSpace(b.String())
	if clean == "" {
		return ""
	}

	// Strip common YouTube noise phrases only if meaningful text remains.
	padded := " " + clean + " "
	for _, phrase := range youtubeNoisePhrases {
		candidate := strings.ReplaceAll(padded, " "+phrase+" ", " ")
		if strings.TrimSpace(candidate) != "" {
			padded = candidate
		}
	}
	return strings.Join(strings.Fields(padded), " ")
}

// normalizeArtistText additionally removes YouTube channel suffixes like "- Topic" or "VEVO".
func normalizeArtistText(s string) string {
	trimmed := strings.TrimSpace(s)
	lower := strings.ToLower(trimmed)
	if strings.HasSuffix(lower, " - topic") {
		trimmed = trimmed[:len(trimmed)-len(" - topic")]
	}
	norm := NormalizeTrackText(trimmed)
	if strings.HasSuffix(norm, " vevo") && len(norm) > len(" vevo") {
		norm = strings.TrimSpace(strings.TrimSuffix(norm, " vevo"))
	} else if strings.HasSuffix(norm, "vevo") && len(norm) > len("vevo") {
		norm = strings.TrimSpace(strings.TrimSuffix(norm, "vevo"))
	}
	return norm
}

func tokenF1Similarity(a, b string) float64 {
	ta := strings.Fields(a)
	tb := strings.Fields(b)
	if len(ta) == 0 && len(tb) == 0 {
		return 1.0
	}
	if len(ta) == 0 || len(tb) == 0 {
		return 0.0
	}

	countsA := make(map[string]int, len(ta))
	for _, t := range ta {
		countsA[t]++
	}
	countsB := make(map[string]int, len(tb))
	for _, t := range tb {
		countsB[t]++
	}

	overlap := 0
	for tok, ca := range countsA {
		if cb := countsB[tok]; cb > 0 {
			if ca < cb {
				overlap += ca
			} else {
				overlap += cb
			}
		}
	}
	return float64(2*overlap) / float64(len(ta)+len(tb))
}

func levenshteinSimilarity(a, b string) float64 {
	ra := []rune(a)
	rb := []rune(b)
	if len(ra) == 0 && len(rb) == 0 {
		return 1.0
	}
	if len(ra) == 0 || len(rb) == 0 {
		return 0.0
	}

	if len(ra) < len(rb) {
		ra, rb = rb, ra
	}
	prev := make([]int, len(rb)+1)
	curr := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		curr[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			del := prev[j] + 1
			ins := curr[j-1] + 1
			sub := prev[j-1] + cost
			m := del
			if ins < m {
				m = ins
			}
			if sub < m {
				m = sub
			}
			curr[j] = m
		}
		prev, curr = curr, prev
	}
	maxLen := len(ra)
	return 1.0 - float64(prev[len(rb)])/float64(maxLen)
}

// TextSimilarity computes a normalized [0,1] similarity score combining token F1
// and character edit similarity.
func TextSimilarity(a, b string) float64 {
	na := NormalizeTrackText(a)
	nb := NormalizeTrackText(b)
	if na == "" && nb == "" {
		return 1.0
	}
	if na == "" || nb == "" {
		return 0.0
	}
	if na == nb {
		return 1.0
	}
	score := 0.6*tokenF1Similarity(na, nb) + 0.4*levenshteinSimilarity(na, nb)
	compact := 0.90 * levenshteinSimilarity(strings.ReplaceAll(na, " ", ""), strings.ReplaceAll(nb, " ", ""))
	if compact > score {
		return compact
	}
	return score
}

// HasVersionConflict reports whether exactly one title carries a semantic version
// marker (live, cover, remix, acoustic, instrumental, karaoke, slowed, nightcore, etc.).
func HasVersionConflict(a, b string) bool {
	na := " " + NormalizeTrackText(a) + " "
	nb := " " + NormalizeTrackText(b) + " "
	for _, kw := range versionKeywords {
		inA := strings.Contains(na, " "+kw+" ")
		inB := strings.Contains(nb, " "+kw+" ")
		if inA != inB {
			return true
		}
	}
	return false
}

// CompareTrackMetadata evaluates whether fingerprint-identified metadata agrees
// with expected metadata.
func CompareTrackMetadata(expected, matched FileMeta, fileDurSec, matchedDurSec, expectedDurSec int) (bool, string) {
	if matched.Title == "" || matched.Artist == "" {
		return false, "incomplete fingerprint metadata"
	}
	if HasVersionConflict(expected.Title, matched.Title) {
		return false, fmt.Sprintf("version mismatch (%q vs %q)", expected.Title, matched.Title)
	}

	expTitle := strings.TrimSpace(expected.Title)
	expArtist := strings.TrimSpace(expected.Artist)

	// YouTube video titles often follow "Artist - Title"; check stripped title suffix too.
	strippedTitle := expTitle
	artistInTitle := false
	if idx := strings.Index(expTitle, " - "); idx > 0 {
		prefix := expTitle[:idx]
		if TextSimilarity(prefix, matched.Artist) >= 0.70 {
			artistInTitle = true
			strippedTitle = strings.TrimSpace(expTitle[idx+3:])
		} else if expArtist != "" && TextSimilarity(prefix, expArtist) >= 0.70 {
			strippedTitle = strings.TrimSpace(expTitle[idx+3:])
		}
	}
	if !artistInTitle {
		normMatchedArtist := normalizeArtistText(matched.Artist)
		if normMatchedArtist != "" && strings.Contains(" "+NormalizeTrackText(expTitle)+" ", " "+normMatchedArtist+" ") {
			artistInTitle = true
		}
	}

	titleSim := TextSimilarity(expTitle, matched.Title)
	if alt := TextSimilarity(strippedTitle, matched.Title); alt > titleSim {
		titleSim = alt
	}

	if expectedDurSec > 0 && fileDurSec > 0 {
		diff := expectedDurSec - fileDurSec
		if diff < 0 {
			diff = -diff
		}
		if diff > 20 && titleSim < 0.90 {
			return false, fmt.Sprintf("duration mismatch (%ds vs expected %ds)", fileDurSec, expectedDurSec)
		}
	}

	if expArtist == "" {
		if titleSim >= 0.75 {
			return true, "title matches"
		}
		return false, fmt.Sprintf("title mismatch (%q vs %q)", expTitle, matched.Title)
	}

	artistSim := TextSimilarity(normalizeArtistText(expArtist), normalizeArtistText(matched.Artist))
	if (artistSim >= 0.65 && titleSim >= 0.70) || (artistInTitle && titleSim >= 0.70) {
		return true, "artist and title match"
	}

	// If matched duration also differs noticeably from file, mention it cleanly.
	if matchedDurSec > 0 && fileDurSec > 0 {
		diff := matchedDurSec - fileDurSec
		if diff < 0 {
			diff = -diff
		}
		if diff > maxDurationDeltaSec {
			return false, fmt.Sprintf("metadata & duration mismatch (%q - %q)", matched.Artist, matched.Title)
		}
	}

	return false, fmt.Sprintf("%s - %s != %s - %s", expArtist, expTitle, matched.Artist, matched.Title)
}

// ---------------------------------------------------------------------------
// FFprobe / FFmpeg Media Helpers
// ---------------------------------------------------------------------------

// ProbeMediaInfo reads whole-second duration and embedded title/artist/album tags via ffprobe.
func ProbeMediaInfo(binDir, path string) (int, FileMeta, error) {
	ffprobeBin := resolveToolBinary(binDir, ffprobeBinaryName())
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, ffprobeBin,
		"-v", "error",
		"-show_entries", "format=duration:format_tags:stream_tags",
		"-of", "json",
		path,
	)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return 0, FileMeta{}, fmt.Errorf("ffprobe failed: %s", msg)
	}

	var parsed struct {
		Format struct {
			Duration string            `json:"duration"`
			Tags     map[string]string `json:"tags"`
		} `json:"format"`
		Streams []struct {
			Tags map[string]string `json:"tags"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		return 0, FileMeta{}, fmt.Errorf("ffprobe json parse failed: %w", err)
	}

	var durSec int
	if parsed.Format.Duration != "" {
		if f, err := strconv.ParseFloat(strings.TrimSpace(parsed.Format.Duration), 64); err == nil && f > 0 {
			durSec = int(math.Round(f))
		}
	}

	var meta FileMeta
	meta.Extension = filepath.Ext(path)
	readTags := func(tags map[string]string) {
		for k, v := range tags {
			v = strings.TrimSpace(v)
			if v == "" {
				continue
			}
			switch strings.ToLower(k) {
			case "title":
				if meta.Title == "" {
					meta.Title = v
				}
			case "artist", "album_artist":
				if meta.Artist == "" || strings.ToLower(k) == "artist" {
					meta.Artist = v
				}
			case "album":
				if meta.Album == "" {
					meta.Album = v
				}
			}
		}
	}
	readTags(parsed.Format.Tags)
	for _, s := range parsed.Streams {
		readTags(s.Tags)
	}

	return durSec, meta, nil
}

// GenerateChromaprint runs FFmpeg's built-in chromaprint muxer to produce a base64 fingerprint.
func GenerateChromaprint(binDir, path string) (string, error) {
	ffmpegBin := resolveToolBinary(binDir, ffmpegBinaryName())
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, ffmpegBin,
		"-hide_banner",
		"-loglevel", "error",
		"-i", path,
		"-t", "120",
		"-f", "chromaprint",
		"-fp_format", "base64",
		"-",
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("ffmpeg chromaprint failed: %s", msg)
	}
	fp := strings.TrimSpace(stdout.String())
	if fp == "" {
		return "", errors.New("ffmpeg chromaprint produced empty fingerprint")
	}
	return fp, nil
}

// ExtractMiddleClip writes a ~15s MP3 clip from the middle of path for AudD lookup.
func ExtractMiddleClip(binDir, path string, durationSec int) (string, error) {
	tmpFile, err := os.CreateTemp("", "fetchit-audd-*.mp3")
	if err != nil {
		return "", err
	}
	clipPath := tmpFile.Name()
	tmpFile.Close()

	start := 0
	if durationSec > 25 {
		start = (durationSec - 15) / 2
	}

	ffmpegBin := resolveToolBinary(binDir, ffmpegBinaryName())
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	args := []string{
		"-hide_banner",
		"-loglevel", "error",
		"-y",
		"-ss", strconv.Itoa(start),
		"-t", "15",
		"-i", path,
		"-vn",
		"-c:a", "libmp3lame",
		"-b:a", "128k",
		clipPath,
	}
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, ffmpegBin, args...)
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		_ = os.Remove(clipPath)
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("ffmpeg clip extract failed: %s", msg)
	}
	return clipPath, nil
}

// ReembedMetadataFFmpeg updates title/artist/album/track tags losslessly using EmbedBasicMetadataWithOptions.
func ReembedMetadataFFmpeg(binDir, filePath string, meta FileMeta) error {
	return EmbedBasicMetadataWithOptions(filePath, trackMetaFromFileMeta(meta), nil, MetadataOptions{
		BinDir: binDir,
	})
}

// ---------------------------------------------------------------------------
// AcoustID Backend
// ---------------------------------------------------------------------------

// AcoustIDVerifier verifies tracks against AcoustID using FFmpeg chromaprint.
type AcoustIDVerifier struct {
	APIKey          string
	BinDir          string
	Endpoint        string
	Client          *http.Client
	Limiter         *RateLimiter
	ProbeFunc       func(binDir, path string) (int, FileMeta, error)
	FingerprintFunc func(binDir, path string) (string, error)
}

type acoustIDResponse struct {
	Status string `json:"status"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	Results []struct {
		ID         string  `json:"id"`
		Score      float64 `json:"score"`
		Recordings []struct {
			ID       string  `json:"id"`
			Title    string  `json:"title"`
			Duration float64 `json:"duration"`
			Artists  []struct {
				ID         string `json:"id"`
				Name       string `json:"name"`
				JoinPhrase string `json:"joinphrase"`
			} `json:"artists"`
			ReleaseGroups []struct {
				ID    string `json:"id"`
				Title string `json:"title"`
				Type  string `json:"type"`
			} `json:"releasegroups"`
		} `json:"recordings"`
	} `json:"results"`
}

// Verify fingerprints path and queries AcoustID via POST application/x-www-form-urlencoded.
func (v *AcoustIDVerifier) Verify(path string, expected FileMeta) (VerifyResult, error) {
	if strings.TrimSpace(v.APIKey) == "" {
		return VerifyResult{Status: VerifyStatusUnverified, Backend: "acoustid", Reason: "no API key"}, nil
	}

	probe := v.ProbeFunc
	if probe == nil {
		probe = ProbeMediaInfo
	}
	fpFn := v.FingerprintFunc
	if fpFn == nil {
		fpFn = GenerateChromaprint
	}

	durSec, _, err := probe(v.BinDir, path)
	if err != nil || durSec <= 0 {
		if err == nil {
			err = errors.New("unknown audio duration")
		}
		return VerifyResult{Status: VerifyStatusUnverified, Backend: "acoustid", Reason: err.Error()}, err
	}

	fp, err := fpFn(v.BinDir, path)
	if err != nil || fp == "" {
		if err == nil {
			err = errors.New("empty chromaprint fingerprint")
		}
		return VerifyResult{Status: VerifyStatusUnverified, Backend: "acoustid", Reason: err.Error()}, err
	}

	limiter := v.Limiter
	if limiter == nil {
		limiter = defaultAcoustIDLimiter
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	if err := limiter.Wait(ctx); err != nil {
		return VerifyResult{Status: VerifyStatusUnverified, Backend: "acoustid", Reason: err.Error()}, err
	}

	endpoint := v.Endpoint
	if endpoint == "" {
		endpoint = defaultAcoustIDEndpoint
	}

	// Space separates meta tokens so url.Values.Encode emits "recordings+releasegroups".
	form := url.Values{}
	form.Set("client", v.APIKey)
	form.Set("duration", strconv.Itoa(durSec))
	form.Set("fingerprint", fp)
	form.Set("meta", "recordings releasegroups")

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return VerifyResult{Status: VerifyStatusUnverified, Backend: "acoustid", Reason: err.Error()}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	client := v.Client
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}

	resp, err := client.Do(req)
	if err != nil {
		return VerifyResult{Status: VerifyStatusUnverified, Backend: "acoustid", Reason: err.Error()}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		err = fmt.Errorf("acoustid HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		return VerifyResult{Status: VerifyStatusUnverified, Backend: "acoustid", Reason: err.Error()}, err
	}

	var ar acoustIDResponse
	if err := json.NewDecoder(resp.Body).Decode(&ar); err != nil {
		return VerifyResult{Status: VerifyStatusUnverified, Backend: "acoustid", Reason: err.Error()}, err
	}
	if ar.Status != "ok" {
		msg := "acoustid lookup failed"
		if ar.Error != nil && ar.Error.Message != "" {
			msg = ar.Error.Message
		}
		return VerifyResult{Status: VerifyStatusUnverified, Backend: "acoustid", Reason: msg}, errors.New(msg)
	}

	type candidateMatch struct {
		meta       FileMeta
		mbid       string
		score      float64
		recDurSec  int
		agrees     bool
		reason     string
		hasAlbumRG bool
	}

	var best *candidateMatch
	for _, res := range ar.Results {
		if res.Score < acoustIDMinScore {
			continue
		}
		for _, rec := range res.Recordings {
			title := strings.TrimSpace(rec.Title)
			if title == "" || len(rec.Artists) == 0 {
				continue
			}

			var artistBuf strings.Builder
			for i, a := range rec.Artists {
				name := strings.TrimSpace(a.Name)
				if name == "" {
					continue
				}
				artistBuf.WriteString(name)
				if i < len(rec.Artists)-1 {
					if a.JoinPhrase != "" {
						artistBuf.WriteString(a.JoinPhrase)
					} else {
						artistBuf.WriteString(", ")
					}
				}
			}
			artist := strings.TrimSpace(artistBuf.String())
			if artist == "" {
				continue
			}

			recDur := int(math.Round(rec.Duration))
			if recDur > 0 && durSec > 0 {
				delta := recDur - durSec
				if delta < 0 {
					delta = -delta
				}
				if delta > maxDurationDeltaSec {
					continue
				}
			}

			album := ""
			hasAlbumRG := false
			for _, rg := range rec.ReleaseGroups {
				if strings.TrimSpace(rg.Title) == "" {
					continue
				}
				if strings.EqualFold(rg.Type, "Album") {
					album = strings.TrimSpace(rg.Title)
					hasAlbumRG = true
					break
				}
				if album == "" {
					album = strings.TrimSpace(rg.Title)
				}
			}

			matchedMeta := FileMeta{
				Title:       title,
				Artist:      artist,
				Album:       album,
				TrackNumber: expected.TrackNumber,
				Extension:   expected.Extension,
			}
			agrees, reason := CompareTrackMetadata(expected, matchedMeta, durSec, recDur, 0)
			cand := &candidateMatch{
				meta:       matchedMeta,
				mbid:       rec.ID,
				score:      res.Score,
				recDurSec:  recDur,
				agrees:     agrees,
				reason:     reason,
				hasAlbumRG: hasAlbumRG,
			}
			if best == nil ||
				(cand.agrees && !best.agrees) ||
				(cand.agrees == best.agrees && (cand.score > best.score || (cand.score == best.score && cand.hasAlbumRG && !best.hasAlbumRG))) {
				best = cand
			}
		}
	}

	if best == nil {
		return VerifyResult{Status: VerifyStatusUnverified, Backend: "acoustid", Reason: "no confident AcoustID match"}, nil
	}

	status := VerifyStatusMismatch
	if best.agrees {
		status = VerifyStatusMatched
	}
	return VerifyResult{
		Status:             status,
		Matched:            best.meta,
		Confidence:         best.score,
		Backend:            "acoustid",
		MBID:               best.mbid,
		MatchedDurationSec: best.recDurSec,
		Reason:             best.reason,
	}, nil
}

// ---------------------------------------------------------------------------
// AudD Backend (Optional Secondary)
// ---------------------------------------------------------------------------

// AudDVerifier verifies tracks via AudD HTTP recognition using a middle 15s audio clip.
type AudDVerifier struct {
	APIKey    string
	BinDir    string
	Endpoint  string
	Client    *http.Client
	ProbeFunc func(binDir, path string) (int, FileMeta, error)
	ClipFunc  func(binDir, path string, durationSec int) (string, error)
}

type audDResponse struct {
	Status string `json:"status"`
	Error  *struct {
		ErrorCode    int    `json:"error_code"`
		ErrorMessage string `json:"error_message"`
	} `json:"error"`
	Result *struct {
		Artist   string `json:"artist"`
		Title    string `json:"title"`
		Album    string `json:"album"`
		Timecode string `json:"timecode"`
		SongLink string `json:"song_link"`
	} `json:"result"`
}

// Verify extracts a middle ~15s clip and uploads it to AudD.
func (v *AudDVerifier) Verify(path string, expected FileMeta) (VerifyResult, error) {
	if strings.TrimSpace(v.APIKey) == "" {
		return VerifyResult{Status: VerifyStatusUnverified, Backend: "audd", Reason: "no API key"}, nil
	}

	probe := v.ProbeFunc
	if probe == nil {
		probe = ProbeMediaInfo
	}
	clipFn := v.ClipFunc
	if clipFn == nil {
		clipFn = ExtractMiddleClip
	}

	durSec, _, err := probe(v.BinDir, path)
	if err != nil {
		// Still attempt from start if probe failed, or degrade cleanly.
		durSec = 0
	}

	clipPath, err := clipFn(v.BinDir, path, durSec)
	if err != nil {
		return VerifyResult{Status: VerifyStatusUnverified, Backend: "audd", Reason: err.Error()}, err
	}
	defer os.Remove(clipPath)

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if err := mw.WriteField("api_token", v.APIKey); err != nil {
		return VerifyResult{Status: VerifyStatusUnverified, Backend: "audd", Reason: err.Error()}, err
	}
	part, err := mw.CreateFormFile("file", filepath.Base(clipPath))
	if err != nil {
		return VerifyResult{Status: VerifyStatusUnverified, Backend: "audd", Reason: err.Error()}, err
	}
	f, err := os.Open(clipPath)
	if err != nil {
		return VerifyResult{Status: VerifyStatusUnverified, Backend: "audd", Reason: err.Error()}, err
	}
	_, copyErr := io.Copy(part, f)
	f.Close()
	if copyErr != nil {
		return VerifyResult{Status: VerifyStatusUnverified, Backend: "audd", Reason: copyErr.Error()}, copyErr
	}
	if err := mw.Close(); err != nil {
		return VerifyResult{Status: VerifyStatusUnverified, Backend: "audd", Reason: err.Error()}, err
	}

	endpoint := v.Endpoint
	if endpoint == "" {
		endpoint = defaultAudDEndpoint
	}

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, &body)
	if err != nil {
		return VerifyResult{Status: VerifyStatusUnverified, Backend: "audd", Reason: err.Error()}, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())

	client := v.Client
	if client == nil {
		client = &http.Client{Timeout: 25 * time.Second}
	}

	resp, err := client.Do(req)
	if err != nil {
		return VerifyResult{Status: VerifyStatusUnverified, Backend: "audd", Reason: err.Error()}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		err = fmt.Errorf("audd HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(errBody)))
		return VerifyResult{Status: VerifyStatusUnverified, Backend: "audd", Reason: err.Error()}, err
	}

	var ar audDResponse
	if err := json.NewDecoder(resp.Body).Decode(&ar); err != nil {
		return VerifyResult{Status: VerifyStatusUnverified, Backend: "audd", Reason: err.Error()}, err
	}
	if ar.Status != "success" {
		msg := "audd lookup failed"
		if ar.Error != nil && ar.Error.ErrorMessage != "" {
			msg = ar.Error.ErrorMessage
		}
		return VerifyResult{Status: VerifyStatusUnverified, Backend: "audd", Reason: msg}, errors.New(msg)
	}
	if ar.Result == nil || strings.TrimSpace(ar.Result.Title) == "" || strings.TrimSpace(ar.Result.Artist) == "" {
		return VerifyResult{Status: VerifyStatusUnverified, Backend: "audd", Reason: "no AudD match"}, nil
	}

	matchedMeta := FileMeta{
		Title:       strings.TrimSpace(ar.Result.Title),
		Artist:      strings.TrimSpace(ar.Result.Artist),
		Album:       strings.TrimSpace(ar.Result.Album),
		TrackNumber: expected.TrackNumber,
		Extension:   expected.Extension,
	}
	agrees, reason := CompareTrackMetadata(expected, matchedMeta, durSec, 0, 0)
	status := VerifyStatusMismatch
	if agrees {
		status = VerifyStatusMatched
	}
	return VerifyResult{
		Status:     status,
		Matched:    matchedMeta,
		Confidence: 1.0,
		Backend:    "audd",
		Reason:     reason,
	}, nil
}

// ---------------------------------------------------------------------------
// Verifier Selection & Batch Decision/Action Pipeline
// ---------------------------------------------------------------------------

// NewConfiguredVerifier returns the active FingerprintVerifier for cfg/env, or nil
// when verification is disabled or no required API key is configured.
func NewConfiguredVerifier(cfg *Config, binDir string) FingerprintVerifier {
	if cfg == nil || !cfg.VerifyMetadata || cfg.DryRun {
		return nil
	}

	acoustKey := strings.TrimSpace(os.Getenv("FETCHIT_ACOUSTID_KEY"))
	auddKey := strings.TrimSpace(os.Getenv("FETCHIT_AUDD_KEY"))
	if acoustKey == "" && auddKey == "" {
		return nil
	}

	backend := strings.ToLower(strings.TrimSpace(cfg.FingerprintBackend))
	if backend == "" {
		backend = "auto"
	}

	switch backend {
	case "acoustid":
		if acoustKey == "" {
			return nil
		}
		return &AcoustIDVerifier{APIKey: acoustKey, BinDir: binDir}
	case "audd":
		if auddKey == "" {
			return nil
		}
		return &AudDVerifier{APIKey: auddKey, BinDir: binDir}
	case "auto":
		if acoustKey != "" {
			return &AcoustIDVerifier{APIKey: acoustKey, BinDir: binDir}
		}
		if auddKey != "" {
			return &AudDVerifier{APIKey: auddKey, BinDir: binDir}
		}
		return nil
	default:
		return nil
	}
}

func isVerificationEnabled(cfg *Config) bool {
	return NewConfiguredVerifier(cfg, "") != nil
}

// VerifyItem binds a finished media file to the metadata FetchIt intended to apply.
type VerifyItem struct {
	Path                string
	Expected            FileMeta
	RenameOpts          RenameOptions
	ExpectedDurationSec int
}

// VerifyBatchDeps allows injecting test doubles into VerifyAndCorrectBatchWithDeps.
type VerifyBatchDeps struct {
	Verifier FingerprintVerifier
	Reembed  func(binDir, filePath string, meta FileMeta) error
}

func safeRenameVerifiedFile(oldPath, targetPath string) (string, error) {
	if oldPath == targetPath {
		return oldPath, nil
	}

	oldInfo, oldErr := os.Stat(oldPath)
	if oldErr != nil {
		return oldPath, oldErr
	}

	destPath := targetPath
	if destInfo, err := os.Stat(destPath); err == nil {
		// Same underlying file (e.g. case-only rename on Windows/macOS) -> rename directly.
		if os.SameFile(oldInfo, destInfo) {
			if err := os.Rename(oldPath, destPath); err != nil {
				return oldPath, err
			}
			return destPath, nil
		}
		// Avoid overwriting an existing unrelated file by appending " (N)".
		ext := filepath.Ext(targetPath)
		stem := strings.TrimSuffix(targetPath, ext)
		disambiguated := ""
		for n := 2; n <= 99; n++ {
			cand := fmt.Sprintf("%s (%d)%s", stem, n, ext)
			if _, statErr := os.Stat(cand); os.IsNotExist(statErr) {
				disambiguated = cand
				break
			}
		}
		if disambiguated == "" {
			return oldPath, fmt.Errorf("destination already exists: %s", targetPath)
		}
		destPath = disambiguated
	}

	if err := os.Rename(oldPath, destPath); err != nil {
		return oldPath, err
	}
	return destPath, nil
}

func formatMetaDisplay(m FileMeta) string {
	if m.Artist != "" && m.Title != "" {
		return fmt.Sprintf("%s - %s", m.Artist, m.Title)
	}
	if m.Title != "" {
		return m.Title
	}
	return m.Artist
}

// VerifyAndCorrectBatch verifies completed files with bounded concurrency decoupled
// from ChunkDownloader, re-tags and renames confident mismatches, and returns the
// final file paths. When unconfigured or disabled, it returns original paths untouched.
func VerifyAndCorrectBatch(cfg *Config, binDir string, items []VerifyItem) []string {
	return VerifyAndCorrectBatchWithDeps(cfg, binDir, items, VerifyBatchDeps{})
}

// VerifyAndCorrectBatchWithDeps runs batch verification using optional injected dependencies.
func VerifyAndCorrectBatchWithDeps(cfg *Config, binDir string, items []VerifyItem, deps VerifyBatchDeps) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.Path
	}
	if len(items) == 0 || cfg == nil || !cfg.VerifyMetadata || cfg.DryRun {
		return out
	}

	verifier := deps.Verifier
	if verifier == nil {
		verifier = NewConfiguredVerifier(cfg, binDir)
	}
	if verifier == nil {
		return out
	}

	reembed := deps.Reembed
	if reembed == nil {
		reembed = ReembedMetadataFFmpeg
	}

	type outcome struct {
		res VerifyResult
		err error
	}
	outcomes := make([]outcome, len(items))

	var eg errgroup.Group
	eg.SetLimit(maxVerifyWorkers)
	for i := range items {
		i := i
		eg.Go(func() error {
			res, err := verifier.Verify(items[i].Path, items[i].Expected)
			outcomes[i] = outcome{res: res, err: err}
			return nil
		})
	}
	_ = eg.Wait()

	for i, it := range items {
		res := outcomes[i].res
		err := outcomes[i].err

		switch res.Status {
		case VerifyStatusMatched:
			// Match agrees -> no-op.
			continue

		case VerifyStatusMismatch:
			// Guard against expected duration mismatch override only if matched lacks substance.
			if res.Matched.Title == "" || res.Matched.Artist == "" {
				continue
			}

			// Re-check duration sanity if caller passed Spotify's expected duration and matched agrees with expected duration?
			// (Already verified by backend; mismatch means audio differs from expected metadata.)
			newMeta := FileMeta{
				Title:       res.Matched.Title,
				Artist:      res.Matched.Artist,
				Album:       res.Matched.Album,
				TrackNumber: it.Expected.TrackNumber,
				Extension:   filepath.Ext(it.Path),
			}
			if newMeta.Extension == "" {
				newMeta.Extension = it.Expected.Extension
			}

			before := formatMetaDisplay(it.Expected)
			after := formatMetaDisplay(newMeta)
			logWarn(fmt.Sprintf("metadata mismatch (%s): %s → %s", res.Backend, before, after))

			if tErr := reembed(binDir, it.Path, newMeta); tErr != nil {
				logWarn(fmt.Sprintf("could not re-embed tags for %s: %v", filepath.Base(it.Path), tErr))
			}

			newName, _ := generateFilename(newMeta, it.RenameOpts)
			targetPath := filepath.Join(filepath.Dir(it.Path), newName)
			finalPath, rErr := safeRenameVerifiedFile(it.Path, targetPath)
			if rErr != nil {
				logWarn(fmt.Sprintf("could not rename %s: %v", filepath.Base(it.Path), rErr))
				continue
			}

			if finalPath != it.Path {
				logSub(fmt.Sprintf("updated: %s → %s", filepath.Base(it.Path), filepath.Base(finalPath)))
			} else {
				logSub(fmt.Sprintf("re-tagged: %s", filepath.Base(finalPath)))
			}
			out[i] = finalPath

		default:
			if cfg.Verbose {
				reason := res.Reason
				if err != nil {
					reason = err.Error()
				}
				if reason == "" {
					reason = "no confident match"
				}
				logSub(fmt.Sprintf("unverified (%s): %s", filepath.Base(it.Path), reason))
			}
		}
	}

	return out
}

// inferMetaFromFilename builds a best-effort FileMeta from a downloaded filename when tags are absent.
func inferMetaFromFilename(filePath string) FileMeta {
	ext := filepath.Ext(filePath)
	stem := strings.TrimSuffix(filepath.Base(filePath), ext)
	// Strip optional leading playlist track number "01 - ".
	if len(stem) >= 5 && stem[0] >= '0' && stem[0] <= '9' && stem[1] >= '0' && stem[1] <= '9' && strings.HasPrefix(stem[2:], " - ") {
		stem = strings.TrimSpace(stem[5:])
	}
	parts := strings.SplitN(stem, " - ", 2)
	if len(parts) == 2 {
		return FileMeta{
			Artist:    strings.TrimSpace(parts[0]),
			Title:     strings.TrimSpace(parts[1]),
			Extension: ext,
		}
	}
	return FileMeta{
		Title:     strings.TrimSpace(stem),
		Extension: ext,
	}
}

var (
	InferMetaFromFilename = inferMetaFromFilename
)
