package test

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func makeSolidJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	c := color.RGBA{R: 40, G: 120, B: 210, A: 255}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("jpeg.Encode(%dx%d): %v", w, h, err)
	}
	return buf.Bytes()
}

func makeSolidPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	c := color.RGBA{R: 220, G: 80, B: 60, A: 255}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode(%dx%d): %v", w, h, err)
	}
	return buf.Bytes()
}

func hasArgPair(args []string, key, val string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == key && args[i+1] == val {
			return true
		}
	}
	return false
}

func hasArgPrefix(args []string, key, prefix string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == key && strings.HasPrefix(args[i+1], prefix) {
			return true
		}
	}
	return false
}

func TestContainerClassificationAndStreamMapping(t *testing.T) {
	sampleMeta := TrackMeta{
		Title:       "Never Gonna Give You Up",
		Artist:      "Rick Astley",
		Album:       "Whenever You Need Somebody",
		AlbumArtist: "Rick Astley",
		TrackNumber: 1,
		TotalTracks: 10,
		DiscNumber:  1,
		Date:        "1987-11-12",
		Genre:       "Pop",
	}

	// Container classification
	cases := []struct {
		ext     string
		isVideo bool
		want    ContainerTagMode
	}{
		{".mp3", false, TagModeAttachedPic},
		{".flac", false, TagModeAttachedPic},
		{".m4a", false, TagModeAttachedPic},
		{".ogg", false, TagModeVorbisPicture},
		{".opus", false, TagModeVorbisPicture},
		{".webm", false, TagModeTagsOnlyAudio},
		{".wav", false, TagModeTagsOnlyAudio},
		{".mp4", false, TagModeVideoTagsOnly},
		{".mkv", false, TagModeVideoTagsOnly},
		{".m4a", true, TagModeVideoTagsOnly},
	}
	for _, tc := range cases {
		if got := classifyContainer(tc.ext, tc.isVideo); got != tc.want {
			t.Errorf("classifyContainer(%q, %v) = %v, want %v", tc.ext, tc.isVideo, got, tc.want)
		}
	}

	// Audio MP3 with cover
	mp3Args := planMetadataFFmpegArgs("/music/song.mp3", "/tmp/cov.jpg", "", "/music/song.meta.tmp.mp3", sampleMeta, MetadataOptions{})
	for _, pair := range [][2]string{
		{"-map", "0:a"},
		{"-map", "1:v"},
		{"-c", "copy"},
		{"-map_metadata", "0"},
		{"-disposition:v:0", "attached_pic"},
		{"-id3v2_version", "3"},
		{"-metadata:s:v", "title=Album cover"},
		{"-metadata:s:v", "comment=Cover (front)"},
		{"-metadata", "title=Never Gonna Give You Up"},
		{"-metadata", "track=1/10"},
		{"-metadata", "disc=1"},
		{"-metadata", "date=1987-11-12"},
		{"-metadata", "genre=Pop"},
	} {
		if !hasArgPair(mp3Args, pair[0], pair[1]) {
			t.Errorf("MP3 with cover missing (%s %s) in %v", pair[0], pair[1], mp3Args)
		}
	}

	// Audio FLAC / M4A with cover (must NOT inject -id3v2_version)
	for _, fpath := range []string{"/music/song.flac", "/music/song.m4a"} {
		args := planMetadataFFmpegArgs(fpath, "/tmp/cov.jpg", "", metaTempPath(fpath), sampleMeta, MetadataOptions{})
		if !hasArgPair(args, "-map", "0:a") || !hasArgPair(args, "-map", "1:v") || !hasArgPair(args, "-disposition:v:0", "attached_pic") {
			t.Errorf("%s with cover missing attached_pic mapping: %v", fpath, args)
		}
		if slices.Contains(args, "-id3v2_version") {
			t.Errorf("%s should not pass -id3v2_version: %v", fpath, args)
		}
	}

	// Audio without new cover preserves existing streams (-map 0)
	noCoverArgs := planMetadataFFmpegArgs("/music/song.flac", "", "", "/music/song.meta.tmp.flac", sampleMeta, MetadataOptions{})
	if !hasArgPair(noCoverArgs, "-map", "0") || hasArgPair(noCoverArgs, "-map", "0:a") {
		t.Errorf("audio without cover must use -map 0 (preserve existing streams): %v", noCoverArgs)
	}

	// Ogg/Opus never uses -map 1:v or -disposition:v:0 attached_pic
	opusWithPic := planMetadataFFmpegArgs("/music/song.opus", "/tmp/cov.jpg", "/tmp/ffmeta.txt", "/music/song.meta.tmp.opus", sampleMeta, MetadataOptions{})
	if hasArgPair(opusWithPic, "-map", "1:v") || slices.Contains(opusWithPic, "attached_pic") {
		t.Errorf("opus must never map 1:v attached_pic stream: %v", opusWithPic)
	}
	if !hasArgPair(opusWithPic, "-map_metadata:s:a:0", "1") || !hasArgPair(opusWithPic, "-metadata:s:a:0", "album=Whenever You Need Somebody") {
		t.Errorf("opus should map Vorbis ffmetadata & stream tags: %v", opusWithPic)
	}
	opusTagsOnly := planMetadataFFmpegArgs("/music/song.ogg", "", "", "/music/song.meta.tmp.ogg", sampleMeta, MetadataOptions{})
	if !hasArgPair(opusTagsOnly, "-map", "0") || !hasArgPair(opusTagsOnly, "-metadata:s:a:0", "artist=Rick Astley") {
		t.Errorf("ogg tags-only mapping mismatch: %v", opusTagsOnly)
	}

	// Video container never uses -map 0:a and never maps cover
	mp4VideoArgs := planMetadataFFmpegArgs("/video/clip.mp4", "/tmp/cov.jpg", "", "/video/clip.meta.tmp.mp4", sampleMeta, MetadataOptions{})
	if hasArgPair(mp4VideoArgs, "-map", "0:a") || hasArgPair(mp4VideoArgs, "-map", "1:v") {
		t.Errorf("video file must never map 0:a or 1:v cover: %v", mp4VideoArgs)
	}
	if !hasArgPair(mp4VideoArgs, "-map", "0") || !hasArgPair(mp4VideoArgs, "-metadata", "title=Never Gonna Give You Up") {
		t.Errorf("video file must preserve -map 0 and write text tags: %v", mp4VideoArgs)
	}

	// --no-tags & --no-cover respected in arg planner
	noTagsArgs := planMetadataFFmpegArgs("/music/song.mp3", "/tmp/cov.jpg", "", "/music/song.meta.tmp.mp3", sampleMeta, MetadataOptions{NoTags: true})
	if hasArgPrefix(noTagsArgs, "-metadata", "title=") {
		t.Errorf("--no-tags should suppress -metadata text tags: %v", noTagsArgs)
	}
	if !hasArgPair(noTagsArgs, "-map", "1:v") {
		t.Errorf("--no-tags should still allow cover stream: %v", noTagsArgs)
	}
	noCovFlagArgs := planMetadataFFmpegArgs("/music/song.mp3", "/tmp/cov.jpg", "", "/music/song.meta.tmp.mp3", sampleMeta, MetadataOptions{NoCover: true})
	if hasArgPair(noCovFlagArgs, "-map", "1:v") {
		t.Errorf("--no-cover should suppress cover mapping: %v", noCovFlagArgs)
	}
	if !hasArgPair(noCovFlagArgs, "-metadata", "title=Never Gonna Give You Up") {
		t.Errorf("--no-cover should still emit text tags: %v", noCovFlagArgs)
	}
}

func TestCoverInspectionAndDecisionLogic(t *testing.T) {
	smallJPG := makeSolidJPEG(t, 640, 640)
	fmtName, w, h, convert := inspectCoverArt(smallJPG)
	if fmtName != "jpeg" || w != 640 || h != 640 || convert {
		t.Errorf("expected small JPEG kept as-is, got fmt=%q %dx%d convert=%v", fmtName, w, h, convert)
	}

	smallPNG := makeSolidPNG(t, 1400, 1400)
	fmtName, w, h, convert = inspectCoverArt(smallPNG)
	if fmtName != "png" || w != 1400 || h != 1400 || convert {
		t.Errorf("expected <=1400 PNG kept as-is, got fmt=%q %dx%d convert=%v", fmtName, w, h, convert)
	}

	// Ensure PrepareCoverArt skips FFmpeg completely for small JPEG/PNG (works even with dummy non-existent binDir)
	outJPG, extJPG, err := prepareCoverArt("/nonexistent-dir", smallJPG)
	if err != nil || extJPG != ".jpg" || !bytes.Equal(outJPG, smallJPG) {
		t.Errorf("expected small JPEG returned verbatim without invoking FFmpeg, got ext=%q len=%d err=%v", extJPG, len(outJPG), err)
	}

	oversizedPNG := makeSolidPNG(t, 1600, 900)
	fmtName, w, h, convert = inspectCoverArt(oversizedPNG)
	if fmtName != "png" || w != 1600 || h != 900 || !convert {
		t.Errorf("expected 1600x900 PNG flagged for conversion, got fmt=%q %dx%d convert=%v", fmtName, w, h, convert)
	}

	webpHeader := []byte("RIFF\x24\x00\x00\x00WEBPVP8 \x18\x00\x00\x00")
	_, _, _, convert = inspectCoverArt(webpHeader)
	if !convert {
		t.Errorf("expected WebP header to require FFmpeg conversion")
	}

	if f := coverScaleFilter(); !strings.Contains(f, "1400") || !strings.Contains(f, "scale=") {
		t.Errorf("unexpected CoverScaleFilter: %q", f)
	}

	// Verify Vorbis METADATA_BLOCK_PICTURE header layout
	b64, err := buildVorbisPictureBlockBase64(smallPNG)
	if err != nil || b64 == "" {
		t.Fatalf("buildVorbisPictureBlockBase64 failed: %v", err)
	}
	rawBlock, decErr := base64.StdEncoding.DecodeString(b64)
	if decErr != nil || len(rawBlock) < 32 {
		t.Fatalf("invalid base64 Vorbis picture block: err=%v len=%d", decErr, len(rawBlock))
	}
	if picType := binary.BigEndian.Uint32(rawBlock[0:4]); picType != 3 {
		t.Errorf("Vorbis picture type = %d, want 3 (Cover front)", picType)
	}
	mimeLen := binary.BigEndian.Uint32(rawBlock[4:8])
	if gotMime := string(rawBlock[8 : 8+mimeLen]); gotMime != "image/png" {
		t.Errorf("Vorbis picture MIME = %q, want image/png", gotMime)
	}
}

func TestCoverCacheDeduplicatesRequests(t *testing.T) {
	smallJPG := makeSolidJPEG(t, 300, 300)
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		switch r.URL.Path {
		case "/cover.jpg":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(smallJPG)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cache := newCoverCache()
	for i := 0; i < 5; i++ {
		got := cache.GetOrFetch("", srv.URL+"/cover.jpg", srv.Client(), nil)
		if !bytes.Equal(got, smallJPG) {
			t.Fatalf("track %d got unexpected cover bytes (%d vs %d)", i, len(got), len(smallJPG))
		}
	}
	if n := atomic.LoadInt32(&hits); n != 1 {
		t.Errorf("expected CoverCache to fetch album cover once across 5 tracks, fetched %d times", n)
	}

	// 404 is cached as nil and never blocks/panics
	for i := 0; i < 3; i++ {
		if got := cache.GetOrFetch("", srv.URL+"/missing.jpg", srv.Client(), nil); got != nil {
			t.Errorf("expected nil cover on 404, got %d bytes", len(got))
		}
	}
	if n := atomic.LoadInt32(&hits); n != 2 {
		t.Errorf("expected CoverCache to record missing URL miss once (total hits=2), got %d", n)
	}
}

func TestMetaTempPathAndCleanup(t *testing.T) {
	cases := map[string]string{
		filepath.Join("dir", "01 - Track.mp3"): filepath.Join("dir", "01 - Track.meta.tmp.mp3"),
		filepath.Join("dir", "Song.flac"):      filepath.Join("dir", "Song.meta.tmp.flac"),
		filepath.Join("dir", "Mix.opus"):       filepath.Join("dir", "Mix.meta.tmp.opus"),
		filepath.Join("dir", "Clip.video.mp4"): filepath.Join("dir", "Clip.video.meta.tmp.mp4"),
	}
	for in, want := range cases {
		got := metaTempPath(in)
		if got != want {
			t.Errorf("metaTempPath(%q) = %q, want %q", in, got, want)
		}
		if filepath.Ext(got) != filepath.Ext(in) {
			t.Errorf("metaTempPath(%q) changed extension: %q", in, got)
		}
	}

	tmpDir := t.TempDir()
	finalMP3 := filepath.Join(tmpDir, "01 - Test Track.mp3")
	tmpMeta := metaTempPath(finalMP3)
	bakMeta := filepath.Join(tmpDir, "01 - Test Track.meta.bak.mp3")
	infoSidecar := filepath.Join(tmpDir, "01 - Test Track.info.json")
	for _, p := range []string{finalMP3, tmpMeta, bakMeta, infoSidecar} {
		if err := os.WriteFile(p, []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	cleanupIntermediateFiles(finalMP3)
	if _, err := os.Stat(finalMP3); err != nil {
		t.Errorf("final file should remain: %v", err)
	}
	for _, leftover := range []string{tmpMeta, bakMeta, infoSidecar} {
		if _, err := os.Stat(leftover); !os.IsNotExist(err) {
			t.Errorf("expected CleanupIntermediateFiles to delete %q", leftover)
		}
	}
}

func TestTaggingFailurePreservesOriginalFile(t *testing.T) {
	tmpDir := t.TempDir()
	origFile := filepath.Join(tmpDir, "01 - Corrupt Audio.mp3")
	origBytes := []byte("ORIGINAL_UNTOUCHED_BYTES_12345")
	if err := os.WriteFile(origFile, origBytes, 0644); err != nil {
		t.Fatal(err)
	}

	cover := makeSolidJPEG(t, 200, 200)
	meta := TrackMeta{Title: "Corrupt", Artist: "Tester", Album: "Album", TrackNumber: 1}

	// Point FETCHIT_FFMPEG to a nonexistent executable so FFmpeg definitely fails,
	// forcing cover failure -> tags-only failure -> original file kept untouched.
	t.Setenv("FETCHIT_FFMPEG", filepath.Join(tmpDir, "does-not-exist-ffmpeg"))
	err := embedBasicMetadataWithOptions(origFile, meta, cover, MetadataOptions{})
	if err == nil {
		t.Fatal("expected error when ffmpeg cannot execute")
	}

	gotBytes, readErr := os.ReadFile(origFile)
	if readErr != nil {
		t.Fatalf("original file unreadable after tagging failure: %v", readErr)
	}
	if !bytes.Equal(gotBytes, origBytes) {
		t.Errorf("original file corrupted on failure: got %q, want %q", gotBytes, origBytes)
	}
	if _, statErr := os.Stat(metaTempPath(origFile)); !os.IsNotExist(statErr) {
		t.Errorf("temp file %q should be cleaned up on failure", metaTempPath(origFile))
	}
}

func TestPerServiceMetadataExtraction(t *testing.T) {
	t.Run("YouTubeMusicAndPlainVideo", func(t *testing.T) {
		musicJSON := `{
			"id": "abc123",
			"title": "Never Gonna Give You Up (Official Video)",
			"uploader": "RickAstleyVEVO",
			"channel": "Rick Astley",
			"track": "Never Gonna Give You Up",
			"artist": "Rick Astley",
			"album": "Whenever You Need Somebody",
			"release_year": 1987,
			"upload_date": "20091025",
			"genre": "Pop",
			"playlist_index": 3,
			"n_entries": 10,
			"thumbnails": [
				{"url": "https://img.test/small.jpg", "width": 120, "height": 90},
				{"url": "https://img.test/maxres.webp", "width": 1280, "height": 720}
			]
		}`
		info, err := parseYTDlpInfoJSON([]byte(musicJSON))
		if err != nil {
			t.Fatalf("parseYTDlpInfoJSON: %v", err)
		}
		meta, cov := extractYouTubeTrackMeta(*info, true, 10)
		if meta.Title != "Never Gonna Give You Up" || meta.Artist != "Rick Astley" || meta.Album != "Whenever You Need Somebody" {
			t.Errorf("unexpected YT music TrackMeta: %+v", meta)
		}
		if meta.TrackNumber != 3 || meta.TotalTracks != 10 || meta.Date != "1987" || meta.Genre != "Pop" {
			t.Errorf("unexpected YT numbers/date/genre: %+v", meta)
		}
		if cov != "https://img.test/maxres.webp" {
			t.Errorf("expected highest-res thumbnail, got %q", cov)
		}

		// Plain video: must NOT invent an album from playlist/title!
		plainJSON := `{
			"id": "jNQXAC9IVRw",
			"title": "Me at the zoo",
			"uploader": "jawed",
			"upload_date": "20050423",
			"thumbnail": "https://img.test/zoo.jpg"
		}`
		plainInfo, err := parseYTDlpInfoJSON([]byte(plainJSON))
		if err != nil {
			t.Fatal(err)
		}
		plainMeta, plainCov := extractYouTubeTrackMeta(*plainInfo, false, 0)
		if plainMeta.Title != "Me at the zoo" || plainMeta.Artist != "jawed" {
			t.Errorf("unexpected plain YT meta: %+v", plainMeta)
		}
		if plainMeta.Album != "" || plainMeta.AlbumArtist != "" {
			t.Errorf("plain YouTube video must not invent album/album_artist, got %+v", plainMeta)
		}
		if plainMeta.Date != "2005-04-23" || plainCov != "https://img.test/zoo.jpg" {
			t.Errorf("unexpected plain YT date/cover: %+v %q", plainMeta, plainCov)
		}
	})

	t.Run("SpotifyEmbedData", func(t *testing.T) {
		trk := SpotifyTrack{
			ID:          "4cOdK2wGLETKBW3PvgPWqT",
			Title:       "Never Gonna Give You Up",
			Artists:     "Rick Astley",
			Album:       "Whenever You Need Somebody",
			AlbumArtist: "Rick Astley",
			TrackNumber: 1,
			TotalTracks: 10,
			DiscNumber:  1,
			ReleaseDate: "1987-11-12",
			CoverURL:    "https://i.scdn.co/image/ab67616d0000b273cover",
		}
		meta, spCov := extractSpotifyTrackMeta(trk, 5, 20) // even in playlist slot 5/20, track's own 1/10 stays authoritative
		if spCov != trk.CoverURL {
			t.Errorf("unexpected Spotify cover URL: %q", spCov)
		}
		if meta.Title != "Never Gonna Give You Up" || meta.Artist != "Rick Astley" || meta.Album != "Whenever You Need Somebody" {
			t.Errorf("unexpected Spotify meta: %+v", meta)
		}
		if meta.TrackNumber != 1 || meta.TotalTracks != 10 || meta.DiscNumber != 1 || meta.Date != "1987-11-12" {
			t.Errorf("unexpected Spotify track/disc/date: %+v", meta)
		}
		if formatTrackTag(meta.TrackNumber, meta.TotalTracks) != "1/10" {
			t.Errorf("unexpected formatted track tag: %q", formatTrackTag(meta.TrackNumber, meta.TotalTracks))
		}
	})

	t.Run("TidalLucidaAndOfficialAPI", func(t *testing.T) {
		if got := upgradeTidalLucidaCoverURL("https://resources.tidal.com/images/abcd-1234/640x640.jpg"); !strings.HasSuffix(got, "/1280x1280.jpg") {
			t.Errorf("expected Tidal cover upgrade to 1280x1280, got %q", got)
		}
		if got := getTidalCoverURL("a1b2-c3d4"); got != "https://resources.tidal.com/images/a1b2/c3d4/1280x1280.jpg" {
			t.Errorf("unexpected getTidalCoverURL: %q", got)
		}

		// Lucida enclosed JSON parse + extraction
		htmlPayload := `<html><script>const x = [{"type":"data","data":null},{"type":"data","data":{"originalService":"tidal","token":"tok","tokenExpiry":999,"info":{"type":"album","title":"Discovery","artists":[{"name":"Daft Punk"}],"trackCount":14,"releaseDate":"2001-03-12T00:00:00Z","genre":"Electronic","coverArtwork":[{"url":"https://resources.tidal.com/images/1111/640x640.jpg"}],"tracks":[{"title":"One More Time","artists":[{"name":"Daft Punk"}],"trackNumber":1,"discNumber":1,"url":"https://tidal.com/track/1"}]}},"uses":{"url":1}}];</script></html>`
		pageData, err := parseLucidaEnclosedJSON(htmlPayload)
		if err != nil {
			t.Fatalf("parseLucidaEnclosedJSON: %v", err)
		}
		lMeta, lCov := extractLucidaTrackMeta(pageData.Info, pageData.Info.Tracks[0], 0, len(pageData.Info.Tracks))
		if lMeta.Title != "One More Time" || lMeta.Album != "Discovery" || lMeta.AlbumArtist != "Daft Punk" || lMeta.TrackNumber != 1 || lMeta.TotalTracks != 14 || lMeta.DiscNumber != 1 || lMeta.Date != "2001-03-12" || lMeta.Genre != "Electronic" {
			t.Errorf("unexpected Lucida Tidal TrackMeta: %+v", lMeta)
		}
		if lCov != "https://resources.tidal.com/images/1111/640x640.jpg" {
			t.Errorf("unexpected Lucida cover URL: %q", lCov)
		}

		// Official Tidal API struct extraction via mocked HTTP JSON
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":             100,
				"title":          "Random Access Memories",
				"cover":          "ab-cd-ef",
				"releaseDate":    "2013-05-17",
				"numberOfTracks": 13,
				"artists":        []any{map[string]any{"name": "Daft Punk"}},
			})
		}))
		defer srv.Close()
		resp, err := http.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		var albResp TidalAlbumResponse
		if err := json.NewDecoder(resp.Body).Decode(&albResp); err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()

		trk := TidalTrackItem{
			Title:        "Get Lucky",
			TrackNumber:  8,
			VolumeNumber: 1,
			Artists:      []TidalArtist{{Name: "Daft Punk"}, {Name: "Pharrell Williams"}},
		}
		oMeta, oCov := extractOfficialTidalTrackMeta(trk, &albResp, true, 7, 13)
		if oMeta.Title != "Get Lucky" || oMeta.Artist != "Daft Punk, Pharrell Williams" || oMeta.Album != "Random Access Memories" || oMeta.AlbumArtist != "Daft Punk" || oMeta.TrackNumber != 8 || oMeta.TotalTracks != 13 || oMeta.DiscNumber != 1 || oMeta.Date != "2013-05-17" {
			t.Errorf("unexpected Official Tidal TrackMeta: %+v", oMeta)
		}
		if oCov != "https://resources.tidal.com/images/ab/cd/ef/1280x1280.jpg" {
			t.Errorf("unexpected Official Tidal cover: %q", oCov)
		}
	})

	t.Run("QobuzOfficialAPI", func(t *testing.T) {
		if got := upgradeQobuzCoverURL("https://static.qobuz.com/images/covers/ab/cd/123_600.jpg"); got != "https://static.qobuz.com/images/covers/ab/cd/123_org.jpg" {
			t.Errorf("unexpected Qobuz cover upgrade: %q", got)
		}

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":                    "999",
				"title":                 "Blue Train",
				"release_date_original": "1958-01-01",
				"tracks_count":          5,
				"artist":                map[string]any{"name": "John Coltrane"},
				"genre":                 map[string]any{"name": "Jazz"},
				"image":                 map[string]any{"large": "https://static.qobuz.com/images/covers/01/02/999_600.jpg"},
				"tracks": map[string]any{
					"total": 5,
					"items": []any{
						map[string]any{
							"id":                    1,
							"title":                 "Blue Train",
							"track_number":          1,
							"media_number":          1,
							"release_date_original": "1958-01-01",
							"performer":             map[string]any{"name": "John Coltrane"},
						},
					},
				},
			})
		}))
		defer srv.Close()

		resp, err := http.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		var alb QobuzAlbumResponse
		if err := json.NewDecoder(resp.Body).Decode(&alb); err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()

		trk := alb.Tracks.Items[0]
		trk.Album.Title = alb.Title
		trk.Album.Artist.Name = alb.Artist.Name
		trk.Album.Genre.Name = alb.Genre.Name
		trk.Album.TracksCount = alb.TracksCount
		trk.Album.Image.Large = alb.Image.Large

		qMeta, qCov := extractOfficialQobuzTrackMeta(trk, alb.Artist.Name, alb.Title, alb.Image.Large, true, 0, len(alb.Tracks.Items))
		if qMeta.Title != "Blue Train" || qMeta.Artist != "John Coltrane" || qMeta.Album != "Blue Train" || qMeta.AlbumArtist != "John Coltrane" || qMeta.TrackNumber != 1 || qMeta.TotalTracks != 5 || qMeta.DiscNumber != 1 || qMeta.Date != "1958-01-01" || qMeta.Genre != "Jazz" {
			t.Errorf("unexpected Official Qobuz TrackMeta: %+v", qMeta)
		}
		if qCov != "https://static.qobuz.com/images/covers/01/02/999_600.jpg" {
			t.Errorf("unexpected Qobuz cover: %q", qCov)
		}
	})
}

type ffprobeStream struct {
	CodecType   string            `json:"codec_type"`
	CodecName   string            `json:"codec_name"`
	Width       int               `json:"width"`
	Height      int               `json:"height"`
	Disposition map[string]int    `json:"disposition"`
	Tags        map[string]string `json:"tags"`
}

type ffprobeResult struct {
	Format struct {
		Tags map[string]string `json:"tags"`
	} `json:"format"`
	Streams []ffprobeStream `json:"streams"`
}

func runFFprobeJSON(t *testing.T, ffprobeBin, filePath string) ffprobeResult {
	t.Helper()
	cmd := exec.Command(ffprobeBin, "-v", "error", "-show_format", "-show_streams", "-of", "json", filePath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("ffprobe failed on %s: %v\n%s", filePath, err, string(out))
	}
	var res ffprobeResult
	if err := json.Unmarshal(out, &res); err != nil {
		t.Fatalf("ffprobe json parse error on %s: %v\n%s", filePath, err, string(out))
	}
	return res
}

func lookupTagCaseInsensitive(m map[string]string, keys ...string) string {
	for _, want := range keys {
		for k, v := range m {
			if strings.EqualFold(k, want) && strings.TrimSpace(v) != "" {
				return v
			}
		}
	}
	return ""
}

func findTagAcrossProbe(res ffprobeResult, keys ...string) string {
	if v := lookupTagCaseInsensitive(res.Format.Tags, keys...); v != "" {
		return v
	}
	for _, s := range res.Streams {
		if v := lookupTagCaseInsensitive(s.Tags, keys...); v != "" {
			return v
		}
	}
	return ""
}

func countAttachedPicStreams(res ffprobeResult) int {
	n := 0
	for _, s := range res.Streams {
		if s.Disposition["attached_pic"] == 1 {
			n++
		}
	}
	return n
}

func TestFFmpegEmbedAndProbeIntegration(t *testing.T) {
	binDir, _ := getBinDir()
	ffmpegBin := resolveToolBinary(binDir, ffmpegBinaryName())
	ffprobeBin := resolveToolBinary(binDir, ffprobeBinaryName())
	if _, err := exec.LookPath(ffmpegBin); err != nil {
		if _, statErr := os.Stat(ffmpegBin); statErr != nil {
			t.Skipf("ffmpeg not available (%s): skipping integration test", ffmpegBin)
		}
	}
	if _, err := exec.LookPath(ffprobeBin); err != nil {
		if _, statErr := os.Stat(ffprobeBin); statErr != nil {
			t.Skipf("ffprobe not available (%s): skipping integration test", ffprobeBin)
		}
	}

	tmpDir := t.TempDir()
	// Generate an oversized 1600x1600 PNG so PrepareCoverArt tests FFmpeg scaling down to <= 1400px too.
	oversizedPNG := makeSolidPNG(t, 1600, 1200)
	meta := TrackMeta{
		Title:       "Test Song",
		Artist:      "Test Artist",
		Album:       "Test Album",
		AlbumArtist: "Album Artist",
		TrackNumber: 3,
		TotalTracks: 12,
		DiscNumber:  2,
		Date:        "1987-11-12",
		Genre:       "Synthpop",
	}

	// Verify WebP/PNG conversion via FFmpeg caps dimension at <= 1400px
	prepped, ext, prepErr := prepareCoverArt(binDir, oversizedPNG)
	if prepErr != nil {
		t.Fatalf("prepareCoverArt on 1600x1200 PNG failed: %v", prepErr)
	}
	fmtName, pw, ph, needMore := inspectCoverArt(prepped)
	if fmtName != "jpeg" || ext != ".jpg" || pw != 1400 || ph > 1400 || needMore {
		t.Errorf("unexpected resized cover result: fmt=%q ext=%q %dx%d needMore=%v", fmtName, ext, pw, ph, needMore)
	}

	// Audio formats supporting attached_pic stream
	for _, audioCase := range []struct {
		ext   string
		codec string
	}{
		{".mp3", "libmp3lame"},
		{".flac", "flac"},
		{".m4a", "aac"},
	} {
		t.Run("AudioAttachedPic_"+audioCase.ext, func(t *testing.T) {
			fPath := filepath.Join(tmpDir, "sample"+audioCase.ext)
			gen := exec.Command(ffmpegBin, "-hide_banner", "-loglevel", "error", "-y",
				"-f", "lavfi", "-i", "anullsrc=r=44100:cl=stereo", "-t", "1",
				"-c:a", audioCase.codec, fPath)
			if out, err := gen.CombinedOutput(); err != nil {
				t.Fatalf("generate %s: %v\n%s", audioCase.ext, err, string(out))
			}

			if err := embedBasicMetadataWithOptions(fPath, meta, oversizedPNG, MetadataOptions{BinDir: binDir}); err != nil {
				t.Fatalf("EmbedBasicMetadata(%s): %v", audioCase.ext, err)
			}

			res := runFFprobeJSON(t, ffprobeBin, fPath)
			if got := findTagAcrossProbe(res, "title"); got != meta.Title {
				t.Errorf("%s title = %q, want %q", audioCase.ext, got, meta.Title)
			}
			if got := findTagAcrossProbe(res, "artist"); got != meta.Artist {
				t.Errorf("%s artist = %q, want %q", audioCase.ext, got, meta.Artist)
			}
			if got := findTagAcrossProbe(res, "album"); got != meta.Album {
				t.Errorf("%s album = %q, want %q", audioCase.ext, got, meta.Album)
			}
			if got := findTagAcrossProbe(res, "album_artist", "album artist"); got != meta.AlbumArtist {
				t.Errorf("%s album_artist = %q, want %q", audioCase.ext, got, meta.AlbumArtist)
			}
			if got := findTagAcrossProbe(res, "track"); !strings.HasPrefix(got, "3") {
				t.Errorf("%s track = %q, want 3/12 or 3", audioCase.ext, got)
			}
			if got := findTagAcrossProbe(res, "date"); !strings.HasPrefix(got, "1987") {
				t.Errorf("%s date = %q, want 1987-11-12 or 1987", audioCase.ext, got)
			}
			if pics := countAttachedPicStreams(res); pics != 1 {
				t.Errorf("%s attached_pic streams = %d, want 1", audioCase.ext, pics)
			}

			// Re-embed with a new cover -> must NOT duplicate cover stream
			secondJPG := makeSolidJPEG(t, 400, 400)
			if err := embedBasicMetadataWithOptions(fPath, meta, secondJPG, MetadataOptions{BinDir: binDir}); err != nil {
				t.Fatalf("re-embed %s failed: %v", audioCase.ext, err)
			}
			res2 := runFFprobeJSON(t, ffprobeBin, fPath)
			if pics := countAttachedPicStreams(res2); pics != 1 {
				t.Errorf("%s re-embed duplicated attached_pic: got %d, want 1", audioCase.ext, pics)
			}
			if _, statErr := os.Stat(metaTempPath(fPath)); !os.IsNotExist(statErr) {
				t.Errorf("leftover temp file %q after embed", metaTempPath(fPath))
			}
		})
	}

	// Ogg/Opus Vorbis comments + METADATA_BLOCK_PICTURE
	for _, vorbisCase := range []struct {
		ext   string
		codec string
	}{
		{".opus", "libopus"},
		{".ogg", "libvorbis"},
	} {
		t.Run("Vorbis_"+vorbisCase.ext, func(t *testing.T) {
			fPath := filepath.Join(tmpDir, "sample"+vorbisCase.ext)
			gen := exec.Command(ffmpegBin, "-hide_banner", "-loglevel", "error", "-y",
				"-f", "lavfi", "-i", "anullsrc=r=48000:cl=stereo", "-t", "1",
				"-c:a", vorbisCase.codec, fPath)
			if out, err := gen.CombinedOutput(); err != nil {
				t.Skipf("codec %s unavailable in ffmpeg (%v): %s", vorbisCase.codec, err, strings.TrimSpace(string(out)))
			}

			smallJPG := makeSolidJPEG(t, 400, 400)
			if err := embedBasicMetadataWithOptions(fPath, meta, smallJPG, MetadataOptions{BinDir: binDir}); err != nil {
				t.Fatalf("EmbedBasicMetadata(%s): %v", vorbisCase.ext, err)
			}

			res := runFFprobeJSON(t, ffprobeBin, fPath)
			if got := findTagAcrossProbe(res, "title"); got != meta.Title {
				t.Errorf("%s title = %q, want %q", vorbisCase.ext, got, meta.Title)
			}
			if got := findTagAcrossProbe(res, "artist"); got != meta.Artist {
				t.Errorf("%s artist = %q, want %q", vorbisCase.ext, got, meta.Artist)
			}
			if got := findTagAcrossProbe(res, "album"); got != meta.Album {
				t.Errorf("%s album = %q, want %q", vorbisCase.ext, got, meta.Album)
			}
			if got := findTagAcrossProbe(res, "track"); !strings.HasPrefix(got, "3") {
				t.Errorf("%s track = %q, want 3/12", vorbisCase.ext, got)
			}
			if got := findTagAcrossProbe(res, "date"); got != meta.Date {
				t.Errorf("%s date = %q, want %q", vorbisCase.ext, got, meta.Date)
			}
			if pics := countAttachedPicStreams(res); pics != 1 {
				t.Errorf("%s attached_pic via METADATA_BLOCK_PICTURE = %d, want 1", vorbisCase.ext, pics)
			}
		})
	}

	// Video MP4: preserve both video + audio streams, text tags only, zero attached_pic
	t.Run("VideoMP4TagsOnly", func(t *testing.T) {
		vPath := filepath.Join(tmpDir, "clip.mp4")
		gen := exec.Command(ffmpegBin, "-hide_banner", "-loglevel", "error", "-y",
			"-f", "lavfi", "-i", "testsrc=duration=1:size=320x240:rate=10",
			"-f", "lavfi", "-i", "anullsrc=r=44100:cl=stereo", "-t", "1",
			"-c:v", "mpeg4", "-c:a", "aac", vPath)
		if out, err := gen.CombinedOutput(); err != nil {
			t.Fatalf("generate mp4 video: %v\n%s", err, string(out))
		}

		smallJPG := makeSolidJPEG(t, 400, 400)
		if err := embedBasicMetadataWithOptions(vPath, TrackMeta{Title: "Video Title", Artist: "Creator", Date: "2024-05-01"}, smallJPG, MetadataOptions{BinDir: binDir, IsVideo: true}); err != nil {
			t.Fatalf("EmbedBasicMetadata(mp4 video): %v", err)
		}

		res := runFFprobeJSON(t, ffprobeBin, vPath)
		if got := findTagAcrossProbe(res, "title"); got != "Video Title" {
			t.Errorf("video title = %q, want Video Title", got)
		}
		if got := findTagAcrossProbe(res, "artist"); got != "Creator" {
			t.Errorf("video artist = %q, want Creator", got)
		}
		if got := findTagAcrossProbe(res, "date"); !strings.HasPrefix(got, "2024-05-01") {
			t.Errorf("video date = %q, want 2024-05-01", got)
		}
		if pics := countAttachedPicStreams(res); pics != 0 {
			t.Errorf("video mp4 must have 0 attached_pic streams, got %d", pics)
		}
		var videoStreams, audioStreams int
		for _, s := range res.Streams {
			switch s.CodecType {
			case "video":
				videoStreams++
			case "audio":
				audioStreams++
			}
		}
		if videoStreams != 1 || audioStreams != 1 {
			t.Errorf("expected 1 video + 1 audio stream preserved, got video=%d audio=%d", videoStreams, audioStreams)
		}
	})

	// Explicit check that WebP encoding via ffmpeg converts to valid JPEG <= 1400px via PrepareCoverArt
	t.Run("FFmpegWebPToJPEGConversion", func(t *testing.T) {
		webpPath := filepath.Join(tmpDir, "cover.webp")
		gen := exec.Command(ffmpegBin, "-hide_banner", "-loglevel", "error", "-y",
			"-f", "lavfi", "-i", "color=c=blue:s=1600x800:d=1",
			"-frames:v", "1", webpPath)
		if out, err := gen.CombinedOutput(); err != nil {
			t.Skipf("libwebp unavailable in ffmpeg (%v): %s", err, strings.TrimSpace(string(out)))
		}
		webpBytes, err := os.ReadFile(webpPath)
		if err != nil {
			t.Fatal(err)
		}
		outBytes, outExt, convErr := prepareCoverArt(binDir, webpBytes)
		if convErr != nil {
			t.Fatalf("PrepareCoverArt(webp): %v", convErr)
		}
		fmtName, w, h, needMore := inspectCoverArt(outBytes)
		if fmtName != "jpeg" || outExt != ".jpg" || w != 1400 || h != 700 || needMore {
			t.Errorf("WebP->JPEG conversion mismatch: fmt=%q ext=%q %dx%d needMore=%v", fmtName, outExt, w, h, needMore)
		}
	})
}
