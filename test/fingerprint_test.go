package test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func intPtr(v int) *int { return &v }

func TestTextNormalizationAndFuzzyMatch(t *testing.T) {
	if got := normalizeTrackText("Never Gonna Give You Up (Official Video) [4K Remaster]"); got != "never gonna give you up" {
		t.Fatalf("normalizeTrackText stripped incorrectly: got %q", got)
	}
	if got := normalizeTrackText("Lyrics"); got != "lyrics" {
		t.Fatalf("standalone title should not be stripped to empty: got %q", got)
	}

	if sim := textSimilarity("Never Gonna Give You Up", "Never Gonna Give You Up (Official Audio)"); sim < 0.99 {
		t.Errorf("expected identical normalized match ~1.0, got %.3f", sim)
	}
	if sim := textSimilarity("RickAstley", "Rick Astley"); sim < 0.85 {
		t.Errorf("expected compact channel match >=0.85, got %.3f", sim)
	}
	if sim := textSimilarity("Rick Astley Never Gonna Give You Up", "Darude Sandstorm"); sim > 0.35 {
		t.Errorf("expected unrelated track similarity <=0.35, got %.3f", sim)
	}

	if !hasVersionConflict("Blinding Lights", "Blinding Lights (Slowed)") {
		t.Errorf("expected version conflict between studio and slowed")
	}
	if !hasVersionConflict("Numb", "Numb (Acoustic Cover)") {
		t.Errorf("expected version conflict between studio and cover")
	}
	if hasVersionConflict("Hotel California (Live)", "Hotel California (Live at MTV)") {
		t.Errorf("did not expect version conflict when both are live")
	}
}

func TestCompareTrackMetadata(t *testing.T) {
	cases := []struct {
		name     string
		expected FileMeta
		matched  FileMeta
		fileDur  int
		matchDur int
		expDur   int
		wantOK   bool
	}{
		{
			name:     "exact match",
			expected: FileMeta{Title: "Never Gonna Give You Up", Artist: "Rick Astley"},
			matched:  FileMeta{Title: "Never Gonna Give You Up", Artist: "Rick Astley"},
			fileDur:  213, matchDur: 213, wantOK: true,
		},
		{
			name:     "youtube title with artist prefix and topic channel",
			expected: FileMeta{Title: "Rick Astley - Never Gonna Give You Up (Official Video)", Artist: "Rick Astley - Topic"},
			matched:  FileMeta{Title: "Never Gonna Give You Up", Artist: "Rick Astley"},
			fileDur:  213, matchDur: 213, wantOK: true,
		},
		{
			name:     "youtube fan uploader with artist in title",
			expected: FileMeta{Title: "Rick Astley - Never Gonna Give You Up", Artist: "ClassicHits80s"},
			matched:  FileMeta{Title: "Never Gonna Give You Up", Artist: "Rick Astley"},
			fileDur:  213, matchDur: 213, wantOK: true,
		},
		{
			name:     "vevo concatenated uploader",
			expected: FileMeta{Title: "Blank Space (Official Video)", Artist: "TaylorSwiftVEVO"},
			matched:  FileMeta{Title: "Blank Space", Artist: "Taylor Swift"},
			fileDur:  231, matchDur: 231, wantOK: true,
		},
		{
			name:     "version conflict disagrees",
			expected: FileMeta{Title: "Blinding Lights", Artist: "The Weeknd"},
			matched:  FileMeta{Title: "Blinding Lights (Remix)", Artist: "The Weeknd"},
			fileDur:  200, matchDur: 202, wantOK: false,
		},
		{
			name:     "wrong artist on long shared title disagrees",
			expected: FileMeta{Title: "I Would Do Anything For Love", Artist: "John Mayer"},
			matched:  FileMeta{Title: "I Would Do Anything For Love", Artist: "Tom Petty"},
			fileDur:  300, matchDur: 300, wantOK: false,
		},
		{
			name:     "wrong song disagrees",
			expected: FileMeta{Title: "Wrong Track", Artist: "Wrong Artist"},
			matched:  FileMeta{Title: "Never Gonna Give You Up", Artist: "Rick Astley"},
			fileDur:  213, matchDur: 213, wantOK: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := compareTrackMetadata(tc.expected, tc.matched, tc.fileDur, tc.matchDur, tc.expDur)
			if got != tc.wantOK {
				t.Errorf("compareTrackMetadata() = %v (%s), want %v", got, reason, tc.wantOK)
			}
		})
	}
}

func TestPhase0ScoreAndSelectYouTubeCandidate(t *testing.T) {
	track := SpotifyTrack{
		ID:         "4cOdK2wGLETKBW3PvgPWqT",
		Title:      "Never Gonna Give You Up",
		Artists:    "Rick Astley",
		DurationMs: intPtr(213573),
	}

	cands := []YTSearchCandidate{
		{ID: "loop1", Title: "Rick Astley - Never Gonna Give You Up (1 Hour Loop)", Duration: 3600},
		{ID: "cover1", Title: "Never Gonna Give You Up (Acoustic Cover)", Channel: "IndieCovers", Duration: 195},
		{ID: "best1", Title: "Never Gonna Give You Up", Channel: "Rick Astley - Topic", Duration: 214},
	}

	best, score := selectBestYouTubeCandidate(track, cands)
	if best == nil || best.ID != "best1" {
		t.Fatalf("expected best candidate 'best1' (score=%.2f), got %+v", score, best)
	}

	badOnly := []YTSearchCandidate{
		{ID: "x1", Title: "Completely Unrelated Podcast Episode", Duration: 1800},
		{ID: "x2", Title: "Never Gonna Give You Up (Slowed + Reverb)", Duration: 265},
	}
	fallback, _ := selectBestYouTubeCandidate(track, badOnly)
	if fallback != nil {
		t.Fatalf("expected nil (ytsearch1 fallback) when all candidates below threshold, got %+v", fallback)
	}
}

func TestAcoustIDVerifierMockHTTP(t *testing.T) {
	var seenMethod, seenContentType, seenRawBody string
	var serverMode string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenMethod = r.Method
		seenContentType = r.Header.Get("Content-Type")
		b, _ := io.ReadAll(r.Body)
		seenRawBody = string(b)

		w.Header().Set("Content-Type", "application/json")
		switch serverMode {
		case "agree":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "ok",
				"results": []any{
					map[string]any{
						"id":    "ac-1",
						"score": 0.96,
						"recordings": []any{
							map[string]any{
								"id":       "mbid-123",
								"title":    "Never Gonna Give You Up",
								"duration": 213.0,
								"artists":  []any{map[string]any{"name": "Rick Astley"}},
								"releasegroups": []any{
									map[string]any{"id": "rg-1", "title": "Whenever You Need Somebody", "type": "Album"},
								},
							},
						},
					},
				},
			})
		case "mismatch":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "ok",
				"results": []any{
					map[string]any{
						"id":    "ac-2",
						"score": 0.93,
						"recordings": []any{
							map[string]any{
								"id":       "mbid-456",
								"title":    "Take On Me",
								"duration": 225.0,
								"artists":  []any{map[string]any{"name": "a-ha"}},
								"releasegroups": []any{
									map[string]any{"id": "rg-2", "title": "Hunting High and Low", "type": "Album"},
								},
							},
						},
					},
				},
			})
		case "low_score":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "ok",
				"results": []any{
					map[string]any{
						"id":    "ac-3",
						"score": 0.42,
						"recordings": []any{
							map[string]any{
								"id":       "mbid-789",
								"title":    "Take On Me",
								"duration": 213.0,
								"artists":  []any{map[string]any{"name": "a-ha"}},
							},
						},
					},
				},
			})
		case "dur_mismatch":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "ok",
				"results": []any{
					map[string]any{
						"id":    "ac-4",
						"score": 0.95,
						"recordings": []any{
							map[string]any{
								"id":       "mbid-999",
								"title":    "Take On Me",
								"duration": 400.0, // >15s off from 213s
								"artists":  []any{map[string]any{"name": "a-ha"}},
							},
						},
					},
				},
			})
		case "invalid_key":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "error",
				"error":  map[string]any{"code": 4, "message": "invalid API key"},
			})
		}
	}))
	defer srv.Close()

	verifier := &AcoustIDVerifier{
		APIKey:   "test-acoustid-key",
		Endpoint: srv.URL,
		Client:   srv.Client(),
		Limiter:  newRateLimiter(0),
		ProbeFunc: func(_, _ string) (int, FileMeta, error) {
			return 213, FileMeta{}, nil
		},
		FingerprintFunc: func(_, _ string) (string, error) {
			return "AQAAFAKEPRINT123", nil
		},
	}

	// Agree + check wire format.
	serverMode = "agree"
	res, err := verifier.Verify("dummy.mp3", FileMeta{Title: "Never Gonna Give You Up", Artist: "Rick Astley", Extension: ".mp3"})
	if err != nil {
		t.Fatalf("unexpected error on agree: %v", err)
	}
	if seenMethod != http.MethodPost {
		t.Errorf("expected POST, got %s", seenMethod)
	}
	if !strings.Contains(seenContentType, "application/x-www-form-urlencoded") {
		t.Errorf("expected form-urlencoded Content-Type, got %q", seenContentType)
	}
	for _, wantSub := range []string{"client=test-acoustid-key", "duration=213", "fingerprint=AQAAFAKEPRINT123", "meta=recordings+releasegroups"} {
		if !strings.Contains(seenRawBody, wantSub) {
			t.Errorf("AcoustID POST body %q missing %q", seenRawBody, wantSub)
		}
	}
	if res.Status != VerifyStatusMatched || res.MBID != "mbid-123" {
		t.Errorf("unexpected agree result: %+v", res)
	}

	// Confident mismatch.
	serverMode = "mismatch"
	res, err = verifier.Verify("dummy.mp3", FileMeta{Title: "Wrong Song", Artist: "Wrong Artist", Extension: ".mp3"})
	if err != nil || res.Status != VerifyStatusMismatch {
		t.Fatalf("expected mismatch without error, got %+v err=%v", res, err)
	}
	if res.Matched.Artist != "a-ha" || res.Matched.Title != "Take On Me" || res.Matched.Album != "Hunting High and Low" {
		t.Errorf("unexpected matched metadata: %+v", res.Matched)
	}

	// Low score -> unverified.
	serverMode = "low_score"
	res, err = verifier.Verify("dummy.mp3", FileMeta{Title: "Wrong Song", Artist: "Wrong Artist"})
	if err != nil || res.Status != VerifyStatusUnverified {
		t.Errorf("expected unverified on low score, got %+v err=%v", res, err)
	}

	// Duration sanity mismatch -> unverified.
	serverMode = "dur_mismatch"
	res, err = verifier.Verify("dummy.mp3", FileMeta{Title: "Wrong Song", Artist: "Wrong Artist"})
	if err != nil || res.Status != VerifyStatusUnverified {
		t.Errorf("expected unverified on duration mismatch, got %+v err=%v", res, err)
	}

	// Invalid API key -> unverified + error, zero crash.
	serverMode = "invalid_key"
	res, err = verifier.Verify("dummy.mp3", FileMeta{Title: "Wrong Song", Artist: "Wrong Artist"})
	if err == nil || res.Status != VerifyStatusUnverified {
		t.Errorf("expected unverified + err on invalid key, got %+v err=%v", res, err)
	}

	// Empty key -> immediate unverified without network request.
	seenMethod = ""
	emptyVerifier := &AcoustIDVerifier{APIKey: "", Endpoint: srv.URL}
	res, err = emptyVerifier.Verify("dummy.mp3", FileMeta{Title: "Song"})
	if err != nil || res.Status != VerifyStatusUnverified || seenMethod != "" {
		t.Errorf("expected silent no-op for missing key, got %+v err=%v method=%q", res, err, seenMethod)
	}
}

func TestAudDVerifierMockHTTP(t *testing.T) {
	tmpClip, err := os.CreateTemp("", "fetchit-audd-test-*.mp3")
	if err != nil {
		t.Fatal(err)
	}
	clipPath := tmpClip.Name()
	_, _ = tmpClip.WriteString("fake-mp3-bytes")
	tmpClip.Close()

	var seenToken, seenFilename string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Fatalf("ParseMultipartForm: %v", err)
		}
		seenToken = r.FormValue("api_token")
		_, fh, err := r.FormFile("file")
		if err != nil {
			t.Fatalf("FormFile: %v", err)
		}
		seenFilename = fh.Filename
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "success",
			"result": map[string]any{
				"artist": "Daft Punk",
				"title":  "Get Lucky",
				"album":  "Random Access Memories",
			},
		})
	}))
	defer srv.Close()

	verifier := &AudDVerifier{
		APIKey:   "audd-key",
		Endpoint: srv.URL,
		Client:   srv.Client(),
		ProbeFunc: func(_, _ string) (int, FileMeta, error) {
			return 248, FileMeta{}, nil
		},
		ClipFunc: func(_, _ string, _ int) (string, error) {
			return clipPath, nil
		},
	}

	res, err := verifier.Verify("track.mp3", FileMeta{Title: "Wrong", Artist: "Wrong", Extension: ".mp3"})
	if err != nil {
		t.Fatalf("AudD Verify error: %v", err)
	}
	if seenToken != "audd-key" || seenFilename == "" {
		t.Errorf("unexpected multipart fields: token=%q file=%q", seenToken, seenFilename)
	}
	if res.Status != VerifyStatusMismatch || res.Matched.Artist != "Daft Punk" || res.Matched.Title != "Get Lucky" {
		t.Errorf("unexpected AudD result: %+v", res)
	}
	if _, statErr := os.Stat(clipPath); !os.IsNotExist(statErr) {
		t.Errorf("expected temp AudD clip %s to be deleted after lookup", clipPath)
	}
}

func TestRateLimiterEnforcesInterval(t *testing.T) {
	rl := newRateLimiter(45 * time.Millisecond)
	start := time.Now()
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = rl.Wait(context.Background())
		}()
	}
	wg.Wait()
	elapsed := time.Since(start)
	if elapsed < 75*time.Millisecond {
		t.Errorf("expected >=75ms for 3 spaced calls at 45ms interval, got %v", elapsed)
	}
}

func TestNewConfiguredVerifierBackendSelection(t *testing.T) {
	t.Setenv("FETCHIT_ACOUSTID_KEY", "")
	t.Setenv("FETCHIT_AUDD_KEY", "")

	cfgOn := &Config{VerifyMetadata: true, FingerprintBackend: "auto"}
	if got := newConfiguredVerifier(cfgOn, ""); got != nil {
		t.Errorf("expected nil verifier when no keys set, got %T", got)
	}

	t.Setenv("FETCHIT_ACOUSTID_KEY", "ac-key")
	t.Setenv("FETCHIT_AUDD_KEY", "au-key")

	if got := newConfiguredVerifier(cfgOn, ""); got == nil {
		t.Fatal("expected non-nil verifier")
	} else if _, ok := got.(*AcoustIDVerifier); !ok {
		t.Errorf("expected auto to prefer AcoustIDVerifier, got %T", got)
	}

	if got := newConfiguredVerifier(&Config{VerifyMetadata: true, FingerprintBackend: "audd"}, ""); got == nil {
		t.Fatal("expected AudDVerifier")
	} else if _, ok := got.(*AudDVerifier); !ok {
		t.Errorf("expected AudDVerifier, got %T", got)
	}

	if got := newConfiguredVerifier(&Config{VerifyMetadata: false, FingerprintBackend: "auto"}, ""); got != nil {
		t.Errorf("expected nil when VerifyMetadata=false, got %T", got)
	}
	if got := newConfiguredVerifier(&Config{VerifyMetadata: true, DryRun: true, FingerprintBackend: "auto"}, ""); got != nil {
		t.Errorf("expected nil in DryRun, got %T", got)
	}
}

type stubVerifier struct {
	results map[string]VerifyResult
	errs    map[string]error
}

func (s *stubVerifier) Verify(path string, _ FileMeta) (VerifyResult, error) {
	base := filepath.Base(path)
	return s.results[base], s.errs[base]
}

func TestVerifyAndCorrectBatchDecisionAndAct(t *testing.T) {
	tmpDir := t.TempDir()

	agreePath := filepath.Join(tmpDir, "01 - Rick Astley - Never Gonna Give You Up.mp3")
	wrongPath := filepath.Join(tmpDir, "02 - Wrong Artist - Wrong Title.mp3")
	unverifiedPath := filepath.Join(tmpDir, "03 - Unknown Artist - Mystery.mp3")

	for _, p := range []string{agreePath, wrongPath, unverifiedPath} {
		if err := os.WriteFile(p, []byte("audio-data"), 0644); err != nil {
			t.Fatal(err)
		}
	}

	opts := defaultRenameOptions(true)
	items := []VerifyItem{
		{
			Path:       agreePath,
			Expected:   FileMeta{Title: "Never Gonna Give You Up", Artist: "Rick Astley", TrackNumber: 1, Extension: ".mp3"},
			RenameOpts: opts,
		},
		{
			Path:       wrongPath,
			Expected:   FileMeta{Title: "Wrong Title", Artist: "Wrong Artist", TrackNumber: 2, Extension: ".mp3"},
			RenameOpts: opts,
		},
		{
			Path:       unverifiedPath,
			Expected:   FileMeta{Title: "Mystery", Artist: "Unknown Artist", TrackNumber: 3, Extension: ".mp3"},
			RenameOpts: opts,
		},
	}

	// Disabled / unconfigured -> strict no-op even without verifier.
	t.Setenv("FETCHIT_ACOUSTID_KEY", "")
	t.Setenv("FETCHIT_AUDD_KEY", "")
	noopPaths := verifyAndCorrectBatch(&Config{VerifyMetadata: true}, "", items)
	if noopPaths[1] != wrongPath {
		t.Errorf("expected no-op when unconfigured, got %q", noopPaths[1])
	}

	var retagged []FileMeta
	var reembeddedFiles []string
	deps := VerifyBatchDeps{
		Verifier: &stubVerifier{
			results: map[string]VerifyResult{
				filepath.Base(agreePath): {
					Status:  VerifyStatusMatched,
					Backend: "acoustid",
					Matched: FileMeta{Title: "Never Gonna Give You Up", Artist: "Rick Astley"},
				},
				filepath.Base(wrongPath): {
					Status:  VerifyStatusMismatch,
					Backend: "acoustid",
					Matched: FileMeta{Title: "Take On Me", Artist: "a-ha", Album: "Hunting High and Low"},
				},
				filepath.Base(unverifiedPath): {
					Status:  VerifyStatusUnverified,
					Backend: "acoustid",
					Reason:  "rate limited",
				},
			},
			errs: map[string]error{
				filepath.Base(unverifiedPath): errors.New("HTTP 429"),
			},
		},
		Reembed: func(_ string, filePath string, meta FileMeta) error {
			reembeddedFiles = append(reembeddedFiles, filepath.Base(filePath))
			retagged = append(retagged, meta)
			return nil
		},
	}

	// Capture stdout while Verbose is false to ensure mismatches still log clearly.
	origStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	gotPaths := verifyAndCorrectBatchWithDeps(&Config{VerifyMetadata: true, Verbose: false}, "", items, deps)
	w.Close()
	os.Stdout = origStdout

	var logBuf bytes.Buffer
	_, _ = io.Copy(&logBuf, r)
	r.Close()
	logged := logBuf.String()

	if gotPaths[0] != agreePath {
		t.Errorf("agree track path changed unexpectedly: %q", gotPaths[0])
	}
	wantCorrected := filepath.Join(tmpDir, "02 - a-ha - Take On Me.mp3")
	if gotPaths[1] != wantCorrected {
		t.Errorf("mismatch track path = %q, want %q", gotPaths[1], wantCorrected)
	}
	if _, statErr := os.Stat(wantCorrected); statErr != nil {
		t.Errorf("expected renamed file at %q: %v", wantCorrected, statErr)
	}
	if _, statErr := os.Stat(wrongPath); !os.IsNotExist(statErr) {
		t.Errorf("expected old mismatched filename %q to be replaced", wrongPath)
	}
	if gotPaths[2] != unverifiedPath {
		t.Errorf("unverified track path changed unexpectedly: %q", gotPaths[2])
	}
	if len(reembeddedFiles) != 1 || reembeddedFiles[0] != filepath.Base(wrongPath) {
		t.Errorf("expected exactly mismatch file re-embedded, got %v", reembeddedFiles)
	}
	if len(retagged) != 1 || retagged[0].Title != "Take On Me" || retagged[0].Artist != "a-ha" || retagged[0].Album != "Hunting High and Low" || retagged[0].TrackNumber != 2 {
		t.Errorf("unexpected retagged FileMeta: %+v", retagged)
	}
	if !strings.Contains(logged, "metadata mismatch (acoustid)") || !strings.Contains(logged, "a-ha - Take On Me") {
		t.Errorf("expected mismatch log even outside --verbose, got %q", logged)
	}
}
