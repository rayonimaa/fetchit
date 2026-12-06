package modules

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"
)

const (
	// Keep each HTTP Range request <= 8 MiB so CDNs that throttle after an initial ~10 MiB burst
	// (such as googlevideo.com) deliver every segment at burst rate instead of throttling.
	maxRangeChunkSize int64 = 8 * 1024 * 1024
	dlBufferSize            = 128 * 1024
	readStallTimeout        = 30 * time.Second
)

// DownloadStats records execution details of the last Download call.
type DownloadStats struct {
	Stage             string // "multiStream" or "singleStream"
	Retries           int
	FallbackTriggered bool
	UsedRange         bool
}

// NewChunkHTTPClient creates a pooled HTTP/1.1 client with connection/header timeouts
// and no whole-body Client.Timeout (stalls are caught per-read instead of killing fast large transfers).
func NewChunkHTTPClient(conns int) *http.Client {
	if conns <= 0 {
		conns = 8
	}
	maxConns := conns*2 + 4
	if maxConns < 16 {
		maxConns = 16
	}
	transport := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConnsPerHost:   maxConns,
		DisableCompression:    true,
		ForceAttemptHTTP2:     false,
	}
	return &http.Client{Transport: transport}
}

// Typed errors — recoverable ones trigger the singleStream fallback; fatal ones do not.
var (
	// Recoverable: server does not honour Range requests.
	ErrRangeUnsupported = errors.New("server does not support range requests")
	// Recoverable: content length is unknown so the file cannot be pre-allocated.
	ErrSizeUnknown = errors.New("content size unknown; cannot multi-stream")
	// Recoverable: 401/403/416 on a range request.
	ErrAuthRejected = errors.New("range request rejected (401/403/416)")
	// Recoverable: a chunk exhausted its retry budget.
	ErrChunkFailed = errors.New("chunk download failed after retries")
	// Recoverable: final byte count does not match the declared content length.
	ErrSizeMismatch = errors.New("downloaded size does not match expected")
)

func isRecoverableDownloadErr(err error) bool {
	return errors.Is(err, ErrRangeUnsupported) ||
		errors.Is(err, ErrAuthRejected) ||
		errors.Is(err, ErrChunkFailed) ||
		errors.Is(err, ErrSizeMismatch)
}

// ChunkDownloader fetches a URL using N parallel HTTP Range requests (IDM/aria2c style).
// Partial files are kept on context cancellation to allow future resume.
type ChunkDownloader struct {
	URL          string
	Headers      map[string]string
	Connections  int
	MinChunkSize int64
	Client       *http.Client
	LastStats    DownloadStats
}

// sectionWriter writes into a specific byte offset of a file without buffering.
type sectionWriter struct {
	f      *os.File
	offset int64
}

func (sw *sectionWriter) Write(p []byte) (int, error) {
	n, err := sw.f.WriteAt(p, sw.offset)
	sw.offset += int64(n)
	return n, err
}

// Download fetches d.URL into dest using parallel range requests when the server supports it.
// Falls back to single-stream on probe failure, size below MinChunkSize, or any recoverable
// multi-stream error. On context cancellation the partial file is kept on disk for future resume.
func (d *ChunkDownloader) Download(ctx context.Context, dest string, onProgress func(done, total int64)) error {
	conns := d.Connections
	if conns <= 0 {
		conns = 8
	}
	minChunk := d.MinChunkSize
	if minChunk <= 0 {
		minChunk = 10 * 1024 * 1024
	}

	client := d.Client
	if client == nil {
		client = NewChunkHTTPClient(conns)
	}

	d.LastStats = DownloadStats{}
	var retries atomic.Int64

	size, rangeOK := d.probe(ctx, client)

	if !rangeOK || size <= 0 || size < minChunk {
		d.LastStats.Stage = "singleStream"
		probeSize := size
		if !rangeOK {
			probeSize = 0
		}
		err := d.singleStream(ctx, client, dest, probeSize, &retries, onProgress)
		d.LastStats.Retries = int(retries.Load())
		return err
	}

	err := d.multiStream(ctx, client, dest, size, conns, &retries, onProgress)
	if err == nil {
		d.LastStats.Stage = "multiStream"
		d.LastStats.UsedRange = true
		d.LastStats.Retries = int(retries.Load())
		return nil
	}

	// Fatal: context cancelled — keep partial file and return immediately (no fallback).
	if ctx.Err() != nil {
		d.LastStats.Stage = "multiStream"
		d.LastStats.Retries = int(retries.Load())
		return ctx.Err()
	}

	// Recoverable: clean the incomplete file, then try single-stream.
	if isRecoverableDownloadErr(err) {
		os.Remove(dest)
		logWarn(fmt.Sprintf("multi-thread download failed (%v), falling back to single stream", err))
		d.LastStats.Stage = "singleStream"
		d.LastStats.FallbackTriggered = true
		// If Range itself was rejected, go straight to un-ranged GET; otherwise keep ranged chunks.
		fallbackSize := size
		if errors.Is(err, ErrAuthRejected) || errors.Is(err, ErrRangeUnsupported) {
			fallbackSize = 0
		}
		fbErr := d.singleStream(ctx, client, dest, fallbackSize, &retries, onProgress)
		d.LastStats.Retries = int(retries.Load())
		return fbErr
	}

	d.LastStats.Stage = "multiStream"
	d.LastStats.Retries = int(retries.Load())
	return err
}

// probe sends a Range: bytes=0-0 request to determine whether the server supports range
// requests and what the total content length is. Returns (size, rangeSupported).
func (d *ChunkDownloader) probe(ctx context.Context, client *http.Client) (int64, bool) {
	req, err := http.NewRequestWithContext(ctx, "GET", d.URL, nil)
	if err != nil {
		return 0, false
	}
	req.Header.Set("Range", "bytes=0-0")
	for k, v := range d.Headers {
		req.Header.Set(k, v)
	}

	resp, err := client.Do(req)
	if err != nil {
		return 0, false
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body) //nolint

	if resp.StatusCode != http.StatusPartialContent {
		return 0, false
	}
	if strings.EqualFold(strings.TrimSpace(resp.Header.Get("Accept-Ranges")), "none") {
		return 0, false
	}

	// Content-Range: bytes 0-0/TOTAL
	cr := resp.Header.Get("Content-Range")
	if cr == "" {
		return 0, false
	}
	parts := strings.Split(cr, "/")
	if len(parts) != 2 {
		return 0, false
	}
	total, err := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
	if err != nil || total <= 0 {
		return 0, false
	}
	return total, true
}

// streamBodyTo reads resp.Body into writeFn while resetting a per-read inactivity timer.
func streamBodyTo(parentCtx, reqCtx context.Context, cancelReq context.CancelFunc, body io.Reader, writeFn func([]byte) (int, error), onBytes func(int)) error {
	stallTimer := time.AfterFunc(readStallTimeout, cancelReq)
	defer stallTimer.Stop()

	buf := make([]byte, dlBufferSize)
	for {
		n, rErr := body.Read(buf)
		if n > 0 {
			stallTimer.Reset(readStallTimeout)
			if _, wErr := writeFn(buf[:n]); wErr != nil {
				return wErr
			}
			if onBytes != nil {
				onBytes(n)
			}
		}
		if rErr != nil {
			if rErr == io.EOF {
				return nil
			}
			if parentCtx.Err() != nil {
				return parentCtx.Err()
			}
			if reqCtx.Err() != nil {
				return fmt.Errorf("read stalled for %v", readStallTimeout)
			}
			return rErr
		}
		if err := parentCtx.Err(); err != nil {
			return err
		}
	}
}

// singleStream downloads sequentially: uses <=8 MiB Range chunks when knownSize > 0 so CDNs that
// throttle un-ranged GET (like googlevideo.com) run at full burst speed, falling back cleanly
// to un-ranged GET if range requests are rejected or ignored.
func (d *ChunkDownloader) singleStream(ctx context.Context, client *http.Client, dest string, knownSize int64, retries *atomic.Int64, onProgress func(done, total int64)) error {
	if knownSize > 0 {
		err := d.singleStreamRanged(ctx, client, dest, knownSize, retries, onProgress)
		if err == nil {
			d.LastStats.UsedRange = true
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Only fall back to un-ranged GET when range failed after probes succeeded.
		os.Remove(dest)
		d.LastStats.FallbackTriggered = true
		return d.singleStreamUnranged(ctx, client, dest, knownSize, onProgress)
	}
	return d.singleStreamUnranged(ctx, client, dest, knownSize, onProgress)
}

func (d *ChunkDownloader) singleStreamRanged(ctx context.Context, client *http.Client, dest string, size int64, retries *atomic.Int64, onProgress func(done, total int64)) error {
	f, err := os.Create(dest)
	if err != nil {
		return err
	}
	closed := false
	defer func() {
		if !closed {
			f.Close()
		}
	}()

	var done int64
	for offset := int64(0); offset < size; {
		end := offset + maxRangeChunkSize - 1
		if end >= size {
			end = size - 1
		}
		want := end - offset + 1

		var chunkErr error
		var directBody *http.Response
		for attempt := 0; attempt < 3; attempt++ {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if attempt > 0 {
				retries.Add(1)
				delay := time.Duration(1<<uint(attempt-1)) * time.Second
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(delay):
				}
			}

			reqCtx, cancelReq := context.WithCancel(ctx)
			req, rErr := http.NewRequestWithContext(reqCtx, "GET", d.URL, nil)
			if rErr != nil {
				cancelReq()
				return rErr
			}
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", offset, end))
			for k, v := range d.Headers {
				req.Header.Set(k, v)
			}

			resp, doErr := client.Do(req)
			if doErr != nil {
				cancelReq()
				chunkErr = doErr
				continue
			}

			if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusRequestedRangeNotSatisfiable {
				resp.Body.Close()
				cancelReq()
				return fmt.Errorf("%w: HTTP %d", ErrAuthRejected, resp.StatusCode)
			}
			if resp.StatusCode == http.StatusOK {
				if offset == 0 {
					// Server ignored Range at offset 0 and returned the full stream; reuse this connection.
					directBody = resp
					defer cancelReq()
					break
				}
				io.Copy(io.Discard, resp.Body) //nolint
				resp.Body.Close()
				cancelReq()
				return fmt.Errorf("%w: server returned 200 instead of 206", ErrRangeUnsupported)
			}
			if resp.StatusCode != http.StatusPartialContent {
				code := resp.StatusCode
				resp.Body.Close()
				cancelReq()
				if code == http.StatusServiceUnavailable || code == http.StatusBadGateway ||
					code == http.StatusGatewayTimeout || code == http.StatusInternalServerError {
					chunkErr = fmt.Errorf("HTTP %d", code)
					continue
				}
				return fmt.Errorf("unexpected HTTP %d", code)
			}

			sw := &sectionWriter{f: f, offset: offset}
			chunkProgress := offset
			chunkErr = streamBodyTo(ctx, reqCtx, cancelReq, resp.Body, sw.Write, func(n int) {
				chunkProgress += int64(n)
				if onProgress != nil {
					onProgress(chunkProgress, size)
				}
			})
			resp.Body.Close()
			cancelReq()
			if chunkErr != nil {
				continue
			}
			got := sw.offset - offset
			if got != want {
				chunkErr = fmt.Errorf("%w: got %d bytes, want %d", ErrSizeMismatch, got, want)
				continue
			}
			done = offset + want
			chunkErr = nil
			break
		}

		if directBody != nil {
			reqCtx, cancelReq := context.WithCancel(ctx)
			total := size
			if total <= 0 {
				total = directBody.ContentLength
			}
			sw := &sectionWriter{f: f, offset: 0}
			var directDone int64
			sErr := streamBodyTo(ctx, reqCtx, cancelReq, directBody.Body, sw.Write, func(n int) {
				directDone += int64(n)
				if onProgress != nil {
					onProgress(directDone, total)
				}
			})
			directBody.Body.Close()
			cancelReq()
			closed = true
			f.Close()
			return sErr
		}

		if chunkErr != nil {
			return chunkErr
		}
		offset = done
	}

	closed = true
	if err := f.Close(); err != nil {
		return err
	}
	if onProgress != nil {
		onProgress(size, size)
	}
	return nil
}

// singleStreamUnranged falls back to a plain streaming download — no range requests.
func (d *ChunkDownloader) singleStreamUnranged(ctx context.Context, client *http.Client, dest string, knownSize int64, onProgress func(done, total int64)) error {
	reqCtx, cancelReq := context.WithCancel(ctx)
	defer cancelReq()

	req, err := http.NewRequestWithContext(reqCtx, "GET", d.URL, nil)
	if err != nil {
		return err
	}
	for k, v := range d.Headers {
		req.Header.Set(k, v)
	}

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return fmt.Errorf("HTTP %d for %s", resp.StatusCode, d.URL)
	}

	total := knownSize
	if total <= 0 {
		total = resp.ContentLength
	}

	f, err := os.Create(dest)
	if err != nil {
		return err
	}

	var done int64
	sErr := streamBodyTo(ctx, reqCtx, cancelReq, resp.Body, f.Write, func(n int) {
		done += int64(n)
		if onProgress != nil {
			onProgress(done, total)
		}
	})
	closeErr := f.Close()
	if sErr != nil {
		if ctx.Err() == nil {
			os.Remove(dest)
		}
		return sErr
	}
	return closeErr
}

// multiStream downloads the file using up to N parallel range-request goroutines,
// keeping each range chunk <= maxRangeChunkSize (8 MiB) to avoid per-request CDN throttling.
// WriteAt fills each chunk's bytes in-place; no merge pass is needed.
// Partial file is kept on cancellation to enable future resume.
func (d *ChunkDownloader) multiStream(ctx context.Context, client *http.Client, dest string, size int64, conns int, retries *atomic.Int64, onProgress func(done, total int64)) error {
	f, err := os.Create(dest)
	if err != nil {
		return err
	}
	if err := f.Truncate(size); err != nil {
		f.Close()
		return err
	}

	type chunk struct {
		start, end int64
	}

	chunkSize := (size + int64(conns) - 1) / int64(conns)
	if chunkSize > maxRangeChunkSize {
		chunkSize = maxRangeChunkSize
	}
	if chunkSize < 1 {
		chunkSize = 1
	}

	var chunks []chunk
	for start := int64(0); start < size; start += chunkSize {
		end := start + chunkSize - 1
		if end >= size {
			end = size - 1
		}
		chunks = append(chunks, chunk{start: start, end: end})
	}

	var totalDone atomic.Int64

	// Progress ticker — reports every 200ms; joined before return to avoid races.
	stopProgress := make(chan struct{})
	var progressWG sync.WaitGroup
	if onProgress != nil {
		progressWG.Add(1)
		go func() {
			defer progressWG.Done()
			t := time.NewTicker(200 * time.Millisecond)
			defer t.Stop()
			for {
				select {
				case <-stopProgress:
					return
				case <-t.C:
					onProgress(totalDone.Load(), size)
				}
			}
		}()
	}

	eg, egCtx := errgroup.WithContext(ctx)
	eg.SetLimit(conns)
	for _, ch := range chunks {
		ch := ch
		eg.Go(func() error {
			return d.fetchChunk(egCtx, client, f, ch.start, ch.end, &totalDone, retries)
		})
	}

	err = eg.Wait()
	close(stopProgress)
	progressWG.Wait()
	f.Close()

	// On cancellation: partial file stays on disk for potential future resume.
	// The caller decides whether to delete it.
	if err != nil {
		return err
	}

	if onProgress != nil {
		onProgress(size, size)
	}
	return nil
}

// fetchChunk downloads bytes [start, end] from the server with up to 3 retries.
// Non-retryable typed errors (ErrAuthRejected, ErrRangeUnsupported) are returned immediately.
func (d *ChunkDownloader) fetchChunk(ctx context.Context, client *http.Client, f *os.File, start, end int64, totalDone, retries *atomic.Int64) error {
	const maxRetries = 3
	var lastErr error
	for attempt := 0; attempt < maxRetries; attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if attempt > 0 {
			if retries != nil {
				retries.Add(1)
			}
			delay := time.Duration(1<<uint(attempt-1)) * time.Second
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(delay):
			}
		}

		var attemptBytes int64
		err := d.doChunk(ctx, client, f, start, end, func(n int) {
			attemptBytes += int64(n)
			totalDone.Add(int64(n))
		})
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Roll back partial attempt bytes so progress stays accurate on retry.
		if attemptBytes > 0 {
			totalDone.Add(-attemptBytes)
		}
		// Non-retryable: surface immediately so the fallback chain can decide.
		if errors.Is(err, ErrAuthRejected) || errors.Is(err, ErrRangeUnsupported) {
			return err
		}
		lastErr = err
	}
	return fmt.Errorf("%w: chunk [%d-%d] after %d retries: %v", ErrChunkFailed, start, end, maxRetries, lastErr)
}

// doChunk performs a single attempt to download the byte range [start, end].
func (d *ChunkDownloader) doChunk(ctx context.Context, client *http.Client, f *os.File, start, end int64, onBytes func(int)) error {
	reqCtx, cancelReq := context.WithCancel(ctx)
	defer cancelReq()

	req, err := http.NewRequestWithContext(reqCtx, "GET", d.URL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	for k, v := range d.Headers {
		req.Header.Set(k, v)
	}

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusServiceUnavailable, http.StatusBadGateway,
		http.StatusGatewayTimeout, http.StatusInternalServerError:
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusRequestedRangeNotSatisfiable:
		return fmt.Errorf("%w: HTTP %d for range [%d-%d]", ErrAuthRejected, resp.StatusCode, start, end)
	case http.StatusOK:
		// Server ignored Range and sent the full body — this would corrupt the file.
		io.Copy(io.Discard, resp.Body)
		return fmt.Errorf("%w: server returned 200 instead of 206 for range [%d-%d]", ErrRangeUnsupported, start, end)
	case http.StatusPartialContent:
		// expected
	default:
		return fmt.Errorf("unexpected HTTP %d for range [%d-%d]", resp.StatusCode, start, end)
	}

	want := end - start + 1
	sw := &sectionWriter{f: f, offset: start}
	if err := streamBodyTo(ctx, reqCtx, cancelReq, resp.Body, sw.Write, onBytes); err != nil {
		return err
	}

	got := sw.offset - start
	if got != want {
		return fmt.Errorf("%w: chunk [%d-%d]: got %d bytes, want %d", ErrSizeMismatch, start, end, got, want)
	}
	return nil
}

// ParseSplitSize parses a human-readable size string like "10M", "500K", or "1048576" into bytes.
func ParseSplitSize(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty size string")
	}
	upper := strings.ToUpper(s)
	var multiplier int64 = 1
	var numStr string
	switch {
	case strings.HasSuffix(upper, "G"):
		multiplier = 1024 * 1024 * 1024
		numStr = s[:len(s)-1]
	case strings.HasSuffix(upper, "M"):
		multiplier = 1024 * 1024
		numStr = s[:len(s)-1]
	case strings.HasSuffix(upper, "K"):
		multiplier = 1024
		numStr = s[:len(s)-1]
	default:
		numStr = s
	}
	n, err := strconv.ParseInt(strings.TrimSpace(numStr), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid size %q: %w", s, err)
	}
	return n * multiplier, nil
}
