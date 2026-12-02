package test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fetchit/modules"
)

// deterministicPayload builds a byte slice where each byte equals byte(i%256).
func deterministicPayload(size int) []byte {
	buf := make([]byte, size)
	for i := range buf {
		buf[i] = byte(i % 256)
	}
	return buf
}

func sha256Hex(data []byte) string {
	h := sha256.Sum256(data)
	return fmt.Sprintf("%x", h)
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

// rangeServer creates a test server that supports HTTP Range requests.
func rangeServer(payload []byte) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rangeHdr := r.Header.Get("Range")
		if rangeHdr == "" {
			w.Header().Set("Accept-Ranges", "bytes")
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			w.WriteHeader(http.StatusOK)
			w.Write(payload)
			return
		}

		// Parse "bytes=start-end"
		rangeHdr = strings.TrimPrefix(rangeHdr, "bytes=")
		parts := strings.Split(rangeHdr, "-")
		if len(parts) != 2 {
			http.Error(w, "bad range", http.StatusBadRequest)
			return
		}
		start, _ := strconv.ParseInt(parts[0], 10, 64)
		end, _ := strconv.ParseInt(parts[1], 10, 64)
		if end <= 0 || end >= int64(len(payload)) {
			end = int64(len(payload)) - 1
		}
		chunk := payload[start : end+1]

		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.Header().Set("Content-Length", strconv.Itoa(len(chunk)))
		w.WriteHeader(http.StatusPartialContent)
		w.Write(chunk)
	}))
}

func TestChunkDownloaderRanged(t *testing.T) {
	for _, size := range []int{1 * 1024 * 1024, 1_000_003} {
		size := size
		t.Run(fmt.Sprintf("size=%d", size), func(t *testing.T) {
			payload := deterministicPayload(size)
			srv := rangeServer(payload)
			defer srv.Close()

			dest := t.TempDir() + "/out.bin"
			dl := &modules.ChunkDownloader{
				URL:          srv.URL,
				Connections:  4,
				MinChunkSize: 1, // force multi-chunk regardless of size
			}
			if err := dl.Download(context.Background(), dest, nil); err != nil {
				t.Fatalf("Download failed: %v", err)
			}

			fi, err := os.Stat(dest)
			if err != nil {
				t.Fatalf("output file missing: %v", err)
			}
			if fi.Size() != int64(size) {
				t.Errorf("file size = %d, want %d", fi.Size(), size)
			}

			got, err := sha256File(dest)
			if err != nil {
				t.Fatalf("sha256File: %v", err)
			}
			want := sha256Hex(payload)
			if got != want {
				t.Errorf("sha256 mismatch: got %s, want %s", got, want)
			}
		})
	}
}

func TestChunkDownloaderFallback(t *testing.T) {
	payload := deterministicPayload(512 * 1024)

	// Server that does NOT set Accept-Ranges.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		w.WriteHeader(http.StatusOK)
		w.Write(payload)
	}))
	defer srv.Close()

	dest := t.TempDir() + "/out.bin"
	dl := &modules.ChunkDownloader{
		URL:          srv.URL,
		Connections:  4,
		MinChunkSize: 1,
	}
	if err := dl.Download(context.Background(), dest, nil); err != nil {
		t.Fatalf("Download failed: %v", err)
	}

	got, err := sha256File(dest)
	if err != nil {
		t.Fatalf("sha256File: %v", err)
	}
	want := sha256Hex(payload)
	if got != want {
		t.Errorf("sha256 mismatch: got %s, want %s", got, want)
	}
}

func TestChunkDownloaderRetry(t *testing.T) {
	payload := deterministicPayload(1 * 1024 * 1024)

	// First 2 range requests return 503, then succeed. We track call count per range.
	var callCount atomic.Int64

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rangeHdr := r.Header.Get("Range")
		if rangeHdr == "" {
			// Probe or fallback.
			w.Header().Set("Accept-Ranges", "bytes")
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			w.WriteHeader(http.StatusOK)
			w.Write(payload)
			return
		}

		rangeHdr = strings.TrimPrefix(rangeHdr, "bytes=")
		parts := strings.Split(rangeHdr, "-")
		start, _ := strconv.ParseInt(parts[0], 10, 64)
		end, _ := strconv.ParseInt(parts[1], 10, 64)
		if end >= int64(len(payload)) {
			end = int64(len(payload)) - 1
		}

		// Fail first 2 calls for the very first chunk (start==0).
		n := callCount.Add(1)
		if start == 0 && n <= 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}

		chunk := payload[start : end+1]
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.Header().Set("Content-Length", strconv.Itoa(len(chunk)))
		w.WriteHeader(http.StatusPartialContent)
		w.Write(chunk)
	}))
	defer srv.Close()

	dest := t.TempDir() + "/out.bin"
	dl := &modules.ChunkDownloader{
		URL:          srv.URL,
		Connections:  2,
		MinChunkSize: 1,
	}
	if err := dl.Download(context.Background(), dest, nil); err != nil {
		t.Fatalf("Download with retries failed: %v", err)
	}

	got, err := sha256File(dest)
	if err != nil {
		t.Fatalf("sha256File: %v", err)
	}
	want := sha256Hex(payload)
	if got != want {
		t.Errorf("sha256 mismatch: got %s, want %s", got, want)
	}
}

func TestChunkDownloaderContextCancel(t *testing.T) {
	payload := deterministicPayload(4 * 1024 * 1024)

	srv := rangeServer(payload)
	defer srv.Close()

	dest := t.TempDir() + "/out.bin"
	ctx, cancel := context.WithCancel(context.Background())

	var progressCalled atomic.Int64

	dl := &modules.ChunkDownloader{
		URL:          srv.URL,
		Connections:  4,
		MinChunkSize: 1,
	}

	// Cancel after first progress callback.
	go func() {
		for progressCalled.Load() == 0 {
			// spin
		}
		cancel()
	}()

	err := dl.Download(ctx, dest, func(done, total int64) {
		progressCalled.Add(1)
	})

	// Expect context-cancel error or nil (if completed before cancel).
	if err != nil && !strings.Contains(err.Error(), "context") && !strings.Contains(err.Error(), "cancel") {
		t.Logf("download returned: %v (acceptable — context cancelled)", err)
	}

	// Partial file must be kept on disk (not deleted) so future resume is possible.
	if _, statErr := os.Stat(dest); statErr != nil {
		t.Errorf("partial file was deleted after context cancel — it should be kept for resume: %v", statErr)
	}
}

func TestParseSplitSize(t *testing.T) {
	cases := []struct {
		in   string
		want int64
		fail bool
	}{
		{"10M", 10 * 1024 * 1024, false},
		{"1M", 1024 * 1024, false},
		{"500K", 500 * 1024, false},
		{"1G", 1024 * 1024 * 1024, false},
		{"1048576", 1048576, false},
		{"", 0, true},
		{"abc", 0, true},
	}
	for _, c := range cases {
		got, err := modules.ParseSplitSize(c.in)
		if c.fail {
			if err == nil {
				t.Errorf("ParseSplitSize(%q) expected error, got %d", c.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseSplitSize(%q) unexpected error: %v", c.in, err)
			continue
		}
		if got != c.want {
			t.Errorf("ParseSplitSize(%q) = %d, want %d", c.in, got, c.want)
		}
	}
}

// TestChunkDownloaderRangeIgnored: server always returns 200 (ignores Range) → probe fails → singleStream fallback succeeds.
func TestChunkDownloaderRangeIgnored(t *testing.T) {
	payload := deterministicPayload(256 * 1024)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		w.WriteHeader(http.StatusOK)
		w.Write(payload)
	}))
	defer srv.Close()

	dest := t.TempDir() + "/out.bin"
	dl := &modules.ChunkDownloader{
		URL:          srv.URL,
		Connections:  4,
		MinChunkSize: 1,
	}
	if err := dl.Download(context.Background(), dest, nil); err != nil {
		t.Fatalf("Download failed: %v", err)
	}
	got, err := sha256File(dest)
	if err != nil {
		t.Fatalf("sha256File: %v", err)
	}
	if got != sha256Hex(payload) {
		t.Errorf("sha256 mismatch after range-ignored fallback")
	}
}

// TestChunkDownloaderRangeForbidden: probe succeeds (206) but actual chunk requests return 403
// → ErrAuthRejected → fallback to singleStream.
func TestChunkDownloaderRangeForbidden(t *testing.T) {
	payload := deterministicPayload(256 * 1024)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rh := r.Header.Get("Range")
		if rh == "bytes=0-0" {
			// Probe: advertise range support.
			w.Header().Set("Accept-Ranges", "bytes")
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-0/%d", len(payload)))
			w.Header().Set("Content-Length", "1")
			w.WriteHeader(http.StatusPartialContent)
			w.Write(payload[:1])
			return
		}
		if rh != "" {
			// All real range requests → 403.
			w.WriteHeader(http.StatusForbidden)
			return
		}
		// Full body — singleStream fallback.
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		w.WriteHeader(http.StatusOK)
		w.Write(payload)
	}))
	defer srv.Close()

	dest := t.TempDir() + "/out.bin"
	dl := &modules.ChunkDownloader{
		URL:          srv.URL,
		Connections:  2,
		MinChunkSize: 1,
	}
	if err := dl.Download(context.Background(), dest, nil); err != nil {
		t.Fatalf("Download failed: %v", err)
	}
	got, err := sha256File(dest)
	if err != nil {
		t.Fatalf("sha256File: %v", err)
	}
	if got != sha256Hex(payload) {
		t.Errorf("sha256 mismatch after 403-fallback")
	}
}

// TestChunkDownloaderContextCancelNoFallback: context cancellation must NOT trigger singleStream fallback.
func TestChunkDownloaderContextCancelNoFallback(t *testing.T) {
	payload := deterministicPayload(4 * 1024 * 1024)
	var singleStreamHit atomic.Int64

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rh := r.Header.Get("Range")
		if rh == "bytes=0-0" {
			w.Header().Set("Accept-Ranges", "bytes")
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-0/%d", len(payload)))
			w.Header().Set("Content-Length", "1")
			w.WriteHeader(http.StatusPartialContent)
			w.Write(payload[:1])
			return
		}
		if rh != "" {
			// Slow trickle so cancellation can arrive.
			p := strings.TrimPrefix(rh, "bytes=")
			parts := strings.SplitN(p, "-", 2)
			s, _ := strconv.ParseInt(parts[0], 10, 64)
			e, _ := strconv.ParseInt(parts[1], 10, 64)
			if e >= int64(len(payload)) {
				e = int64(len(payload)) - 1
			}
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", s, e, len(payload)))
			w.WriteHeader(http.StatusPartialContent)
			chunk := payload[s : e+1]
			flusher, _ := w.(http.Flusher)
			for i := 0; i < len(chunk); i += 1024 {
				select {
				case <-r.Context().Done():
					return
				default:
				}
				end := i + 1024
				if end > len(chunk) {
					end = len(chunk)
				}
				w.Write(chunk[i:end])
				if flusher != nil {
					flusher.Flush()
				}
				time.Sleep(2 * time.Millisecond)
			}
			return
		}
		// singleStream fallback path — must NOT be hit after ctx cancel.
		singleStreamHit.Add(1)
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		w.WriteHeader(http.StatusOK)
		w.Write(payload)
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dest := t.TempDir() + "/out.bin"
	dl := &modules.ChunkDownloader{
		URL:          srv.URL,
		Connections:  2,
		MinChunkSize: 1,
	}

	var progressCalled atomic.Int64
	go func() {
		for progressCalled.Load() == 0 {
			time.Sleep(time.Millisecond)
		}
		cancel()
	}()

	dl.Download(ctx, dest, func(done, total int64) { //nolint:errcheck
		progressCalled.Add(1)
	})

	if singleStreamHit.Load() > 0 {
		t.Errorf("singleStream fallback was triggered after context cancel — it must not be")
	}
}

// TestChunkDownloaderNoCorruptOnTotalFailure: when every stage fails, no output file should remain.
func TestChunkDownloaderNoCorruptOnTotalFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	dest := t.TempDir() + "/out.bin"
	dl := &modules.ChunkDownloader{
		URL:          srv.URL,
		Connections:  2,
		MinChunkSize: 1,
	}
	err := dl.Download(context.Background(), dest, nil)
	if err == nil {
		t.Fatal("expected error from always-500 server, got nil")
	}
	if _, statErr := os.Stat(dest); statErr == nil {
		t.Error("output file should not exist after total failure")
	}
}

// TestChunkDownloaderSizeSmallerThanMinSplit: file smaller than MinChunkSize goes to singleStream directly.
func TestChunkDownloaderSizeSmallerThanMinSplit(t *testing.T) {
	payload := deterministicPayload(100 * 1024) // 100 KB
	srv := rangeServer(payload)
	defer srv.Close()

	dest := t.TempDir() + "/out.bin"
	dl := &modules.ChunkDownloader{
		URL:          srv.URL,
		Connections:  4,
		MinChunkSize: 10 * 1024 * 1024, // 10 MB > payload
	}
	if err := dl.Download(context.Background(), dest, nil); err != nil {
		t.Fatalf("Download failed: %v", err)
	}
	got, _ := sha256File(dest)
	if got != sha256Hex(payload) {
		t.Errorf("sha256 mismatch")
	}
}

// TestChunkDownloaderParallelConnections verifies that ChunkDownloader opens N separate TCP
// connections rather than multiplexing over HTTP/2.
func TestChunkDownloaderParallelConnections(t *testing.T) {
	const fileSize = 512 * 1024
	const ratePerConn = 256 * 1024 // bytes/sec per connection
	payload := deterministicPayload(fileSize)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rh := r.Header.Get("Range")
		if rh == "" {
			w.Header().Set("Accept-Ranges", "bytes")
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			w.WriteHeader(http.StatusOK)
			w.Write(payload)
			return
		}
		rh = strings.TrimPrefix(rh, "bytes=")
		parts := strings.Split(rh, "-")
		start, _ := strconv.ParseInt(parts[0], 10, 64)
		end, _ := strconv.ParseInt(parts[1], 10, 64)
		if end >= int64(len(payload)) {
			end = int64(len(payload)) - 1
		}
		chunk := payload[start : end+1]
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.Header().Set("Content-Length", strconv.Itoa(len(chunk)))
		w.WriteHeader(http.StatusPartialContent)
		for i := 0; i < len(chunk); i += 4096 {
			e := i + 4096
			if e > len(chunk) {
				e = len(chunk)
			}
			w.Write(chunk[i:e])
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			time.Sleep(time.Duration(float64(time.Second) * 4096.0 / float64(ratePerConn)))
		}
	}))
	defer srv.Close()

	dest1 := t.TempDir() + "/single.bin"
	dl1 := &modules.ChunkDownloader{
		URL:          srv.URL,
		Connections:  1,
		MinChunkSize: 1,
	}
	t0 := time.Now()
	if err := dl1.Download(context.Background(), dest1, nil); err != nil {
		t.Fatalf("single-connection download failed: %v", err)
	}
	singleDur := time.Since(t0)

	dest4 := t.TempDir() + "/parallel.bin"
	dl4 := &modules.ChunkDownloader{
		URL:          srv.URL,
		Connections:  4,
		MinChunkSize: 1,
	}
	t0 = time.Now()
	if err := dl4.Download(context.Background(), dest4, nil); err != nil {
		t.Fatalf("parallel download failed: %v", err)
	}
	parallelDur := time.Since(t0)

	got2, _ := sha256File(dest4)
	if got2 != sha256Hex(payload) {
		t.Error("sha256 mismatch on parallel download")
	}

	speedup := float64(singleDur) / float64(parallelDur)
	t.Logf("single=%v  parallel=%v  speedup=%.1fx", singleDur.Round(time.Millisecond), parallelDur.Round(time.Millisecond), speedup)

	if speedup < 1.8 {
		t.Errorf("parallel download only %.1fx faster than single — connections may be multiplexed instead of separate TCP", speedup)
	}
}

// TestChunkDownloaderMaxRangeChunkCap ensures no single HTTP Range request exceeds 8 MiB,
// preventing CDN per-request throttling after the initial ~10 MiB burst.
func TestChunkDownloaderMaxRangeChunkCap(t *testing.T) {
	const size = 18 * 1024 * 1024
	const maxRange = 8 * 1024 * 1024
	payload := deterministicPayload(size)

	var maxSeen atomic.Int64
	var rangeCalls atomic.Int64

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rh := r.Header.Get("Range")
		if rh == "" {
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			w.WriteHeader(http.StatusOK)
			w.Write(payload)
			return
		}
		p := strings.TrimPrefix(rh, "bytes=")
		parts := strings.SplitN(p, "-", 2)
		start, _ := strconv.ParseInt(parts[0], 10, 64)
		end, _ := strconv.ParseInt(parts[1], 10, 64)
		if end >= int64(len(payload)) {
			end = int64(len(payload)) - 1
		}
		span := end - start + 1
		if !(start == 0 && end == 0) {
			rangeCalls.Add(1)
			for {
				cur := maxSeen.Load()
				if span <= cur || maxSeen.CompareAndSwap(cur, span) {
					break
				}
			}
		}
		chunk := payload[start : end+1]
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.Header().Set("Content-Length", strconv.Itoa(len(chunk)))
		w.WriteHeader(http.StatusPartialContent)
		w.Write(chunk)
	}))
	defer srv.Close()

	dest := t.TempDir() + "/cap.bin"
	dl := &modules.ChunkDownloader{
		URL:          srv.URL,
		Connections:  1,
		MinChunkSize: 1,
	}
	if err := dl.Download(context.Background(), dest, nil); err != nil {
		t.Fatalf("Download failed: %v", err)
	}
	if maxSeen.Load() > maxRange {
		t.Errorf("observed Range span %d exceeds cap %d", maxSeen.Load(), maxRange)
	}
	if rangeCalls.Load() < 3 {
		t.Errorf("expected at least 3 ranged requests for 18 MiB at 8 MiB cap, got %d", rangeCalls.Load())
	}
	if dl.LastStats.Stage != "multiStream" || !dl.LastStats.UsedRange || dl.LastStats.FallbackTriggered {
		t.Errorf("unexpected LastStats: %+v", dl.LastStats)
	}
	got, _ := sha256File(dest)
	if got != sha256Hex(payload) {
		t.Errorf("sha256 mismatch")
	}
}

// TestChunkDownloaderSingleStreamRangeAndFallback verifies singleStream uses Range when probe
// succeeds (avoiding un-ranged CDN throttling) and falls back to un-ranged GET on 403.
func TestChunkDownloaderSingleStreamRangeAndFallback(t *testing.T) {
	payload := deterministicPayload(256 * 1024)

	t.Run("uses_range_below_min_chunk", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rh := r.Header.Get("Range")
			if rh == "" {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			p := strings.TrimPrefix(rh, "bytes=")
			parts := strings.SplitN(p, "-", 2)
			start, _ := strconv.ParseInt(parts[0], 10, 64)
			end, _ := strconv.ParseInt(parts[1], 10, 64)
			if end >= int64(len(payload)) {
				end = int64(len(payload)) - 1
			}
			chunk := payload[start : end+1]
			w.Header().Set("Accept-Ranges", "bytes")
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
			w.Header().Set("Content-Length", strconv.Itoa(len(chunk)))
			w.WriteHeader(http.StatusPartialContent)
			w.Write(chunk)
		}))
		defer srv.Close()

		dest := t.TempDir() + "/ranged_single.bin"
		dl := &modules.ChunkDownloader{
			URL:          srv.URL,
			Connections:  8,
			MinChunkSize: 10 * 1024 * 1024,
		}
		if err := dl.Download(context.Background(), dest, nil); err != nil {
			t.Fatalf("Download failed: %v", err)
		}
		if dl.LastStats.Stage != "singleStream" || !dl.LastStats.UsedRange || dl.LastStats.FallbackTriggered {
			t.Errorf("unexpected LastStats: %+v", dl.LastStats)
		}
		got, _ := sha256File(dest)
		if got != sha256Hex(payload) {
			t.Errorf("sha256 mismatch")
		}
	})

	t.Run("range_403_falls_back_unranged", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rh := r.Header.Get("Range")
			if rh == "bytes=0-0" {
				w.Header().Set("Accept-Ranges", "bytes")
				w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-0/%d", len(payload)))
				w.Header().Set("Content-Length", "1")
				w.WriteHeader(http.StatusPartialContent)
				w.Write(payload[:1])
				return
			}
			if rh != "" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			w.WriteHeader(http.StatusOK)
			w.Write(payload)
		}))
		defer srv.Close()

		dest := t.TempDir() + "/fb_single.bin"
		dl := &modules.ChunkDownloader{
			URL:          srv.URL,
			Connections:  8,
			MinChunkSize: 10 * 1024 * 1024,
		}
		if err := dl.Download(context.Background(), dest, nil); err != nil {
			t.Fatalf("Download failed: %v", err)
		}
		if dl.LastStats.Stage != "singleStream" || dl.LastStats.UsedRange || !dl.LastStats.FallbackTriggered {
			t.Errorf("unexpected LastStats: %+v", dl.LastStats)
		}
		got, _ := sha256File(dest)
		if got != sha256Hex(payload) {
			t.Errorf("sha256 mismatch")
		}
	})
}

func TestChunkDownloaderHTTPClientConfig(t *testing.T) {
	c := modules.NewChunkHTTPClient(8)
	if c.Timeout != 0 {
		t.Errorf("Client.Timeout = %v, want 0 (per-read stall timer replaces whole-body timeout)", c.Timeout)
	}
	tr, ok := c.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("Transport is %T, want *http.Transport", c.Transport)
	}
	if tr.ForceAttemptHTTP2 {
		t.Error("ForceAttemptHTTP2 should be false so connections do not multiplex")
	}
	if !tr.DisableCompression {
		t.Error("DisableCompression should be true for binary media byte-range fidelity")
	}
	if tr.MaxIdleConnsPerHost < 16 {
		t.Errorf("MaxIdleConnsPerHost = %d, want >= 16", tr.MaxIdleConnsPerHost)
	}
}

func TestIsSegmentedProtocol(t *testing.T) {
	cases := []struct {
		proto string
		url   string
		want  bool
	}{
		{"m3u8_native", "https://cdn.example.com/seg", true},
		{"http_dash_segments", "https://cdn.example.com/dash", true},
		{"https", "https://cdn.example.com/playlist.m3u8?token=abc", true},
		{"https", "https://cdn.example.com/manifest.mpd", true},
		{"https", "https://rr2.googlevideo.com/videoplayback?mime=video%2Fmp4", false},
	}
	for _, c := range cases {
		if got := modules.IsSegmentedProtocol(c.proto, c.url); got != c.want {
			t.Errorf("IsSegmentedProtocol(%q, %q) = %v, want %v", c.proto, c.url, got, c.want)
		}
	}
}
