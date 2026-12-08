package image_test

import (
	"bytes"
	"context"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/CagoDev/cago/internal/image"
)

// handlerTransport serves requests from an in-memory http.Handler without
// opening any socket.
type handlerTransport struct{ h http.Handler }

func (t handlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	t.h.ServeHTTP(rec, r)
	resp := rec.Result()
	resp.Request = r
	return resp, nil
}

func clientFor(h http.Handler) *http.Client {
	return &http.Client{Transport: handlerTransport{h}}
}

// serveBytes returns a handler serving data with Range support.
func serveBytes(data []byte) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "image.qcow2", time.Time{}, bytes.NewReader(data))
	})
}

func testImage(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*7 + i/251)
	}
	return b
}

func sourceFor(data []byte) image.Source {
	sum := sha512.Sum512(data)
	return image.Source{URL: "https://example.invalid/debian.qcow2", SHA512: hex.EncodeToString(sum[:])}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return b
}

func TestEnsureDownloadsImage(t *testing.T) {
	t.Parallel()
	data := testImage(100_000)
	dir := t.TempDir()
	c := image.New(dir, clientFor(serveBytes(data)))

	path, err := c.Ensure(context.Background(), sourceFor(data), nil)
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if !strings.HasPrefix(path, dir) {
		t.Errorf("path %q is not inside cache dir %q", path, dir)
	}
	if got := readFile(t, path); !bytes.Equal(got, data) {
		t.Errorf("cached content differs from served content (len %d, want %d)", len(got), len(data))
	}
}

// failTransport fails the test if any request is made.
type failTransport struct{ t *testing.T }

func (f failTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	f.t.Errorf("unexpected HTTP request: %s %s", r.Method, r.URL)
	return nil, errors.New("no network in this test")
}

func TestEnsureUsesCachedImageWithoutRequest(t *testing.T) {
	t.Parallel()
	data := testImage(50_000)
	dir := t.TempDir()
	first, err := image.New(dir, clientFor(serveBytes(data))).Ensure(context.Background(), sourceFor(data), nil)
	if err != nil {
		t.Fatalf("first Ensure: %v", err)
	}

	offline := image.New(dir, &http.Client{Transport: failTransport{t}})
	second, err := offline.Ensure(context.Background(), sourceFor(data), nil)
	if err != nil {
		t.Fatalf("second Ensure: %v", err)
	}
	if second != first {
		t.Errorf("path = %q, want %q", second, first)
	}
	if got := readFile(t, second); !bytes.Equal(got, data) {
		t.Errorf("cached content differs")
	}
}

// recordRanges wraps h and records the Range header of every request.
func recordRanges(h http.Handler, ranges *[]string) http.Handler {
	var mu sync.Mutex
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		*ranges = append(*ranges, r.Header.Get("Range"))
		mu.Unlock()
		h.ServeHTTP(w, r)
	})
}

func TestEnsureChecksumMismatch(t *testing.T) {
	t.Parallel()
	good := testImage(40_000)
	bad := bytes.Clone(good)
	bad[1234] ^= 0xff
	dir := t.TempDir()
	src := sourceFor(good)

	_, err := image.New(dir, clientFor(serveBytes(bad))).Ensure(context.Background(), src, nil)
	if !errors.Is(err, image.ErrChecksumMismatch) {
		t.Fatalf("Ensure error = %v, want ErrChecksumMismatch", err)
	}

	// The bad data must not be treated as a cached image: the next call
	// needs the network.
	if _, err := image.New(dir, &http.Client{Transport: failingTransport{}}).Ensure(context.Background(), src, nil); !errors.Is(err, errNetworkUnavailable) {
		t.Fatalf("Ensure without network: error = %v, want it to fail on the network", err)
	}

	// The bad data must not be resumed from: the next download starts over.
	var ranges []string
	path, err := image.New(dir, clientFor(recordRanges(serveBytes(good), &ranges))).Ensure(context.Background(), src, nil)
	if err != nil {
		t.Fatalf("Ensure after mismatch: %v", err)
	}
	if len(ranges) != 1 || ranges[0] != "" {
		t.Errorf("Range headers = %q, want one request without Range", ranges)
	}
	if got := readFile(t, path); !bytes.Equal(got, good) {
		t.Errorf("cached content differs")
	}
}

// failingTransport fails every request without reporting a test failure.
type failingTransport struct{}

func (failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errNetworkUnavailable
}

var errNetworkUnavailable = errors.New("network unavailable")

func TestEnsureHTTPErrorStatus(t *testing.T) {
	t.Parallel()
	notFound := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "gone", http.StatusNotFound)
	})
	data := testImage(10)
	dir := t.TempDir()

	_, err := image.New(dir, clientFor(notFound)).Ensure(context.Background(), sourceFor(data), nil)
	if err == nil {
		t.Fatal("Ensure succeeded on 404")
	}
	if !strings.Contains(err.Error(), "404") {
		t.Errorf("error %q does not mention status 404", err)
	}
	if _, err := image.New(dir, &http.Client{Transport: failingTransport{}}).Ensure(context.Background(), sourceFor(data), nil); err == nil {
		t.Error("error page was cached as the image")
	}
}

func TestEnsureRejectsInvalidDigest(t *testing.T) {
	t.Parallel()
	valid := sourceFor(testImage(10)).SHA512
	tests := []struct {
		name   string
		digest string
	}{
		{"empty", ""},
		{"too short", valid[:127]},
		{"too long", valid + "0"},
		{"not hex", "g" + valid[1:]},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := image.New(t.TempDir(), &http.Client{Transport: failTransport{t}})
			src := image.Source{URL: "https://example.invalid/x", SHA512: tt.digest}
			if _, err := c.Ensure(context.Background(), src, nil); err == nil {
				t.Errorf("Ensure accepted digest %q", tt.digest)
			}
		})
	}
}

func TestEnsureAcceptsUppercaseDigest(t *testing.T) {
	t.Parallel()
	data := testImage(1000)
	src := sourceFor(data)
	src.SHA512 = strings.ToUpper(src.SHA512)
	path, err := image.New(t.TempDir(), clientFor(serveBytes(data))).Ensure(context.Background(), src, nil)
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if got := readFile(t, path); !bytes.Equal(got, data) {
		t.Errorf("cached content differs")
	}
}

// interruptedBody yields data and then, instead of EOF, cancels the download
// and blocks until the request context is done, like a stalled connection
// interrupted by the user.
type interruptedBody struct {
	data   []byte
	cancel context.CancelFunc
	ctx    context.Context
}

func (b *interruptedBody) Read(p []byte) (int, error) {
	if len(b.data) > 0 {
		n := copy(p, b.data)
		b.data = b.data[n:]
		return n, nil
	}
	b.cancel()
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func (b *interruptedBody) Close() error { return nil }

// interruptingTransport answers 200 with a Content-Length of size (-1 for
// none) but only delivers sent before the download is cancelled.
type interruptingTransport struct {
	sent   []byte
	size   int
	cancel context.CancelFunc
}

func (t interruptingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode:    http.StatusOK,
		Status:        "200 OK",
		Header:        http.Header{},
		ContentLength: int64(t.size),
		Body:          &interruptedBody{data: t.sent, cancel: t.cancel, ctx: r.Context()},
		Request:       r,
	}, nil
}

// interrupt runs an Ensure that is cancelled after sent bytes were received.
func interrupt(t *testing.T, dir string, src image.Source, sent []byte, size int) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := image.New(dir, &http.Client{Transport: interruptingTransport{sent: sent, size: size, cancel: cancel}})
	if _, err := c.Ensure(ctx, src, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted Ensure error = %v, want context.Canceled", err)
	}
}

func TestEnsureResumesInterruptedDownload(t *testing.T) {
	t.Parallel()
	data := testImage(100_000)
	src := sourceFor(data)
	dir := t.TempDir()
	interrupt(t, dir, src, data[:30_000], len(data))

	var ranges []string
	path, err := image.New(dir, clientFor(recordRanges(serveBytes(data), &ranges))).Ensure(context.Background(), src, nil)
	if err != nil {
		t.Fatalf("resumed Ensure: %v", err)
	}
	if want := []string{"bytes=30000-"}; !slices.Equal(ranges, want) {
		t.Errorf("Range headers = %q, want %q", ranges, want)
	}
	if got := readFile(t, path); !bytes.Equal(got, data) {
		t.Errorf("cached content differs")
	}
}

// ignoreRange serves data with status 200 regardless of any Range header.
func ignoreRange(data []byte) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.Write(data)
	})
}

func TestEnsureRestartsWhenServerIgnoresRange(t *testing.T) {
	t.Parallel()
	data := testImage(60_000)
	src := sourceFor(data)
	dir := t.TempDir()
	interrupt(t, dir, src, data[:20_000], len(data))

	var ranges []string
	path, err := image.New(dir, clientFor(recordRanges(ignoreRange(data), &ranges))).Ensure(context.Background(), src, nil)
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if want := []string{"bytes=20000-"}; !slices.Equal(ranges, want) {
		t.Errorf("Range headers = %q, want %q", ranges, want)
	}
	if got := readFile(t, path); !bytes.Equal(got, data) {
		t.Errorf("cached content differs (len %d, want %d)", len(got), len(data))
	}
}

func TestEnsureRestartsWhenPartialIsLargerThanImage(t *testing.T) {
	t.Parallel()
	data := testImage(60_000)
	src := sourceFor(data)
	dir := t.TempDir()
	interrupt(t, dir, src, testImage(80_000), 90_000)

	var ranges []string
	path, err := image.New(dir, clientFor(recordRanges(serveBytes(data), &ranges))).Ensure(context.Background(), src, nil)
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if want := []string{"bytes=80000-", ""}; !slices.Equal(ranges, want) {
		t.Errorf("Range headers = %q, want %q", ranges, want)
	}
	if got := readFile(t, path); !bytes.Equal(got, data) {
		t.Errorf("cached content differs (len %d, want %d)", len(got), len(data))
	}
}

// wholeAsPartial answers every request with status 206 but always sends the
// whole content, declaring it honestly in Content-Range.
func wholeAsPartial(data []byte) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(data)-1, len(data)))
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(http.StatusPartialContent)
		w.Write(data)
	})
}

func TestEnsureRestartsWhenPartialResponseHasWrongOffset(t *testing.T) {
	t.Parallel()
	data := testImage(60_000)
	src := sourceFor(data)
	dir := t.TempDir()
	interrupt(t, dir, src, data[:20_000], len(data))

	path, err := image.New(dir, clientFor(wholeAsPartial(data))).Ensure(context.Background(), src, nil)
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if got := readFile(t, path); !bytes.Equal(got, data) {
		t.Errorf("cached content differs (len %d, want %d)", len(got), len(data))
	}
}

func TestEnsureRejectsResponseStartingPastRequestedOffset(t *testing.T) {
	t.Parallel()
	data := testImage(1000)
	tail := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes 10-%d/%d", len(data)-1, len(data)))
		w.WriteHeader(http.StatusPartialContent)
		w.Write(data[10:])
	})
	_, err := image.New(t.TempDir(), clientFor(tail)).Ensure(context.Background(), sourceFor(data), nil)
	if err == nil || errors.Is(err, image.ErrChecksumMismatch) {
		t.Errorf("Ensure error = %v, want an error about the response range", err)
	}
}

// slowBody delivers at most chunk bytes per Read and lets delay of (fake)
// time pass before each one. Like a real connection, it fails once the
// request is aborted.
type slowBody struct {
	r     io.Reader
	chunk int
	delay time.Duration
	ctx   context.Context
	close func() error
}

func (b *slowBody) Read(p []byte) (int, error) {
	synctest.Sleep(b.delay)
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	return b.r.Read(p[:min(len(p), b.chunk)])
}

func (b *slowBody) Close() error { return b.close() }

// slowTransport serves h, delivering each response body slowly.
type slowTransport struct {
	h     http.Handler
	chunk int
	delay time.Duration
}

func (t slowTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := handlerTransport{t.h}.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	resp.Body = &slowBody{r: resp.Body, chunk: t.chunk, delay: t.delay, ctx: r.Context(), close: resp.Body.Close}
	return resp, nil
}

type progressCall struct{ done, total int64 }

func checkProgress(t *testing.T, calls []progressCall, from, size int64, minCalls, maxCalls int) {
	t.Helper()
	if len(calls) < minCalls || len(calls) > maxCalls {
		t.Errorf("progress called %d times, want between %d and %d", len(calls), minCalls, maxCalls)
	}
	if len(calls) == 0 {
		return
	}
	if first := calls[0]; first != (progressCall{from, size}) {
		t.Errorf("first progress = %+v, want %+v", first, progressCall{from, size})
	}
	for i, c := range calls {
		if c.total != size {
			t.Errorf("call %d: total = %d, want %d", i, c.total, size)
		}
		if i > 0 && c.done < calls[i-1].done {
			t.Errorf("call %d: done went backwards from %d to %d", i, calls[i-1].done, c.done)
		}
	}
	if last := calls[len(calls)-1]; last.done != size {
		t.Errorf("last progress done = %d, want %d", last.done, size)
	}
}

func TestEnsureReportsProgressAtLimitedRate(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		// 1000 reads of 100 bytes, one every millisecond: one second in total.
		data := testImage(100_000)
		c := image.New(t.TempDir(), &http.Client{Transport: slowTransport{h: serveBytes(data), chunk: 100, delay: time.Millisecond}})

		var calls []progressCall
		_, err := c.Ensure(context.Background(), sourceFor(data), func(done, total int64) {
			calls = append(calls, progressCall{done, total})
		})
		if err != nil {
			t.Fatalf("Ensure: %v", err)
		}
		// One report at the start (t=0), one each at t=100ms, 200ms, ...,
		// 1000ms while data arrives, and the final one: 1 + 10 + 1.
		checkProgress(t, calls, 0, int64(len(data)), 12, 12)
	})
}

func TestEnsureReportsProgressOfResumedDownload(t *testing.T) {
	t.Parallel()
	data := testImage(100_000)
	src := sourceFor(data)
	dir := t.TempDir()
	interrupt(t, dir, src, data[:30_000], len(data))

	var calls []progressCall
	_, err := image.New(dir, clientFor(serveBytes(data))).Ensure(context.Background(), src, func(done, total int64) {
		calls = append(calls, progressCall{done, total})
	})
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	checkProgress(t, calls, 30_000, int64(len(data)), 1, 1000)
}

func TestEnsureConcurrentCallsDownloadOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		data := testImage(50_000)
		src := sourceFor(data)
		release := make(chan struct{})
		var requests atomic.Int32
		gated := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			<-release
			serveBytes(data).ServeHTTP(w, r)
		})
		c := image.New(t.TempDir(), clientFor(gated))

		var wg sync.WaitGroup
		paths := make([]string, 2)
		errs := make([]error, 2)
		for i := range 2 {
			wg.Go(func() { paths[i], errs[i] = c.Ensure(context.Background(), src, nil) })
		}
		synctest.Wait() // both calls are in progress
		close(release)
		wg.Wait()

		for i := range 2 {
			if errs[i] != nil {
				t.Fatalf("Ensure %d: %v", i, errs[i])
			}
			if got := readFile(t, paths[i]); !bytes.Equal(got, data) {
				t.Errorf("Ensure %d: cached content differs", i)
			}
		}
		if paths[0] != paths[1] {
			t.Errorf("paths differ: %q and %q", paths[0], paths[1])
		}
		if n := requests.Load(); n != 1 {
			t.Errorf("%d HTTP requests, want 1", n)
		}
	})
}

func TestEnsureWaitingCallStopsOnCancel(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		data := testImage(1000)
		src := sourceFor(data)
		release := make(chan struct{})
		gated := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-release
			serveBytes(data).ServeHTTP(w, r)
		})
		c := image.New(t.TempDir(), clientFor(gated))

		var wg sync.WaitGroup
		wg.Go(func() {
			if _, err := c.Ensure(context.Background(), src, nil); err != nil {
				t.Errorf("first Ensure: %v", err)
			}
		})
		synctest.Wait() // the first call is downloading

		ctx, cancel := context.WithCancel(context.Background())
		errc := make(chan error, 1)
		go func() {
			_, err := c.Ensure(ctx, src, nil)
			errc <- err
		}()
		synctest.Wait() // the second call is waiting
		cancel()
		if err := <-errc; !errors.Is(err, context.Canceled) {
			t.Errorf("waiting Ensure error = %v, want context.Canceled", err)
		}
		close(release)
		wg.Wait()
	})
}

func TestEnsureWithNilClientFails(t *testing.T) {
	t.Parallel()
	data := testImage(10)
	_, err := image.New(t.TempDir(), nil).Ensure(context.Background(), sourceFor(data), nil)
	if err == nil || !strings.Contains(err.Error(), "client") {
		t.Errorf("Ensure with nil client: error = %v, want an error about the missing client", err)
	}
}

func TestEnsureReportsUnknownTotal(t *testing.T) {
	t.Parallel()
	data := testImage(5000)
	noLength := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(data) // no Content-Length header
	})
	var calls []progressCall
	_, err := image.New(t.TempDir(), clientFor(noLength)).Ensure(context.Background(), sourceFor(data), func(done, total int64) {
		calls = append(calls, progressCall{done, total})
	})
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if len(calls) == 0 {
		t.Fatal("progress never called")
	}
	for i, c := range calls {
		if c.total != -1 {
			t.Errorf("call %d: total = %d, want -1", i, c.total)
		}
	}
	if first, last := calls[0], calls[len(calls)-1]; first.done != 0 || last.done != int64(len(data)) {
		t.Errorf("progress went from %d to %d, want 0 to %d", first.done, last.done, len(data))
	}
}

func TestEnsureReplacesCorruptedCachedImage(t *testing.T) {
	t.Parallel()
	data := testImage(50_000)
	src := sourceFor(data)
	dir := t.TempDir()
	path, err := image.New(dir, clientFor(serveBytes(data))).Ensure(context.Background(), src, nil)
	if err != nil {
		t.Fatalf("first Ensure: %v", err)
	}
	if err := os.Truncate(path, 10_000); err != nil {
		t.Fatal(err)
	}

	var ranges []string
	path, err = image.New(dir, clientFor(recordRanges(serveBytes(data), &ranges))).Ensure(context.Background(), src, nil)
	if err != nil {
		t.Fatalf("Ensure after corruption: %v", err)
	}
	if want := []string{""}; !slices.Equal(ranges, want) {
		t.Errorf("Range headers = %q, want %q (one full download)", ranges, want)
	}
	if got := readFile(t, path); !bytes.Equal(got, data) {
		t.Errorf("cached content differs (len %d, want %d)", len(got), len(data))
	}
}

func TestEnsureCompletePartialDownload(t *testing.T) {
	t.Parallel()
	data := testImage(40_000)
	corrupted := bytes.Clone(data)
	corrupted[100] ^= 0xff
	tests := []struct {
		name       string
		partial    []byte
		wantRanges []string
	}{
		{"verified without downloading again", data, []string{"bytes=40000-"}},
		{"corrupted is downloaded again", corrupted, []string{"bytes=40000-", ""}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			src := sourceFor(data)
			dir := t.TempDir()
			// Unknown length, so that the download is still waiting for
			// more data after the whole image arrived.
			interrupt(t, dir, src, tt.partial, -1)

			var ranges []string
			path, err := image.New(dir, clientFor(recordRanges(serveBytes(data), &ranges))).Ensure(context.Background(), src, nil)
			if err != nil {
				t.Fatalf("Ensure: %v", err)
			}
			if !slices.Equal(ranges, tt.wantRanges) {
				t.Errorf("Range headers = %q, want %q", ranges, tt.wantRanges)
			}
			if got := readFile(t, path); !bytes.Equal(got, data) {
				t.Errorf("cached content differs")
			}
		})
	}
}

// shortRanges answers a request for "bytes=N-" with at most chunk bytes
// starting at N, and a request without Range with the whole data.
func shortRanges(data []byte, chunk int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var start int
		if _, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-", &start); err != nil {
			w.Write(data)
			return
		}
		end := min(start+chunk, len(data))
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end-1, len(data)))
		w.Header().Set("Content-Length", strconv.Itoa(end-start))
		w.WriteHeader(http.StatusPartialContent)
		w.Write(data[start:end])
	})
}

func TestEnsureContinuesShortPartialResponses(t *testing.T) {
	t.Parallel()
	data := testImage(60_000)
	src := sourceFor(data)
	dir := t.TempDir()
	interrupt(t, dir, src, data[:10_000], len(data))

	var ranges []string
	var calls []progressCall
	path, err := image.New(dir, clientFor(recordRanges(shortRanges(data, 20_000), &ranges))).Ensure(context.Background(), src, func(done, total int64) {
		calls = append(calls, progressCall{done, total})
	})
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if want := []string{"bytes=10000-", "bytes=30000-", "bytes=50000-"}; !slices.Equal(ranges, want) {
		t.Errorf("Range headers = %q, want %q", ranges, want)
	}
	if got := readFile(t, path); !bytes.Equal(got, data) {
		t.Errorf("cached content differs")
	}
	checkProgress(t, calls, 10_000, int64(len(data)), 1, 100)
}

func TestEnsureKeepsPartialOnMalformedContentRange(t *testing.T) {
	t.Parallel()
	data := testImage(30_000)
	tests := []struct{ name, contentRange string }{
		{"missing", ""},
		{"garbage", "bytes garbage"},
		{"last before first", "bytes 10000-9000/30000"},
		{"last beyond total", "bytes 10000-30000/30000"},
		{"bad total", "bytes 10000-29999/many"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			src := sourceFor(data)
			dir := t.TempDir()
			interrupt(t, dir, src, data[:10_000], len(data))
			bad := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Range", tt.contentRange)
				w.WriteHeader(http.StatusPartialContent)
				w.Write(data[10_000:])
			})
			_, err := image.New(dir, clientFor(bad)).Ensure(context.Background(), src, nil)
			if err == nil || errors.Is(err, image.ErrChecksumMismatch) {
				t.Fatalf("Ensure error = %v, want a Content-Range error", err)
			}

			var ranges []string
			if _, err := image.New(dir, clientFor(recordRanges(serveBytes(data), &ranges))).Ensure(context.Background(), src, nil); err != nil {
				t.Fatalf("Ensure: %v", err)
			}
			if want := []string{"bytes=10000-"}; !slices.Equal(ranges, want) {
				t.Errorf("Range headers = %q, want %q (partial data kept)", ranges, want)
			}
		})
	}
}

func TestEnsureRejectsResponseOfWrongSize(t *testing.T) {
	t.Parallel()
	data := testImage(30_000)
	longer := append(bytes.Clone(data), testImage(100)...)
	tests := []struct {
		name    string
		handler http.Handler
	}{
		{"Content-Length", serveBytes(longer)},
		{"Content-Range total", wholeAsPartial(longer)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			src := sourceFor(data)
			src.Size = int64(len(data))
			dir := t.TempDir()
			if tt.name == "Content-Range total" {
				interrupt(t, dir, src, data[:10_000], len(data))
			}
			_, err := image.New(dir, clientFor(tt.handler)).Ensure(context.Background(), src, nil)
			if err == nil || errors.Is(err, image.ErrChecksumMismatch) {
				t.Fatalf("Ensure error = %v, want a size error", err)
			}
			if !strings.Contains(err.Error(), "30100") || !strings.Contains(err.Error(), "30000") {
				t.Errorf("error %q does not name both sizes", err)
			}
		})
	}
}

func TestEnsureWritesAtMostSizeBytes(t *testing.T) {
	t.Parallel()
	data := testImage(30_000)
	src := sourceFor(data)
	src.Size = int64(len(data))
	dir := t.TempDir()
	tooLong := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(data) // no Content-Length header
		w.Write(testImage(50_000))
	})

	var calls []progressCall
	_, err := image.New(dir, clientFor(tooLong)).Ensure(context.Background(), src, func(done, total int64) {
		calls = append(calls, progressCall{done, total})
	})
	if err == nil || errors.Is(err, image.ErrChecksumMismatch) {
		t.Fatalf("Ensure error = %v, want an error about excess data", err)
	}
	for i, c := range calls {
		if c.done > src.Size || c.total != src.Size {
			t.Errorf("call %d: progress = %+v, want done <= %d and total %d", i, c, src.Size, src.Size)
		}
	}

	// The excess was discarded and the image itself kept.
	var ranges []string
	path, err := image.New(dir, clientFor(recordRanges(serveBytes(data), &ranges))).Ensure(context.Background(), src, nil)
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if want := []string{"bytes=30000-"}; !slices.Equal(ranges, want) {
		t.Errorf("Range headers = %q, want %q", ranges, want)
	}
	if got := readFile(t, path); !bytes.Equal(got, data) {
		t.Errorf("cached content differs")
	}
}

func TestEnsureDiscardsPartialLargerThanSize(t *testing.T) {
	t.Parallel()
	data := testImage(60_000)
	src := sourceFor(data)
	dir := t.TempDir()
	interrupt(t, dir, src, testImage(80_000), -1)

	src.Size = int64(len(data))
	var ranges []string
	path, err := image.New(dir, clientFor(recordRanges(serveBytes(data), &ranges))).Ensure(context.Background(), src, nil)
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if want := []string{""}; !slices.Equal(ranges, want) {
		t.Errorf("Range headers = %q, want %q", ranges, want)
	}
	if got := readFile(t, path); !bytes.Equal(got, data) {
		t.Errorf("cached content differs")
	}
}

// stallingBody yields data and then blocks until the request is aborted.
type stallingBody struct {
	data  []byte
	ctx   context.Context
	never chan struct{}
}

func (b *stallingBody) Read(p []byte) (int, error) {
	if len(b.data) > 0 {
		n := copy(p, b.data)
		b.data = b.data[n:]
		return n, nil
	}
	select {
	case <-b.never:
		return 0, io.EOF
	case <-b.ctx.Done():
		return 0, b.ctx.Err()
	}
}

func (b *stallingBody) Close() error { return nil }

// stallingTransport answers with a body that stalls after sent.
type stallingTransport struct {
	sent []byte
	size int
}

func (t stallingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode:    http.StatusOK,
		Status:        "200 OK",
		Header:        http.Header{},
		ContentLength: int64(t.size),
		Body:          &stallingBody{data: t.sent, ctx: r.Context(), never: make(chan struct{})},
		Request:       r,
	}, nil
}

func TestEnsureAbortsStalledDownload(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		data := testImage(30_000)
		src := sourceFor(data)
		dir := t.TempDir()
		c := image.New(dir, &http.Client{Transport: stallingTransport{sent: data[:10_000], size: len(data)}})

		start := time.Now()
		_, err := c.Ensure(context.Background(), src, nil)
		if err == nil || !strings.Contains(err.Error(), "no data") {
			t.Fatalf("Ensure error = %v, want an error about no data arriving", err)
		}
		if elapsed := time.Since(start); elapsed != time.Minute {
			t.Errorf("gave up after %v, want 1m0s", elapsed)
		}

		// The data received before the stall is kept.
		var ranges []string
		if _, err := image.New(dir, clientFor(recordRanges(serveBytes(data), &ranges))).Ensure(context.Background(), src, nil); err != nil {
			t.Fatalf("Ensure: %v", err)
		}
		if want := []string{"bytes=10000-"}; !slices.Equal(ranges, want) {
			t.Errorf("Range headers = %q, want %q", ranges, want)
		}
	})
}

func TestEnsureToleratesSlowSteadyDownload(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		// 30 chunks, each arriving 59 s after the previous one: about 30
		// minutes in total, but never a minute without data.
		data := testImage(30_000)
		c := image.New(t.TempDir(), &http.Client{Transport: slowTransport{h: serveBytes(data), chunk: 1000, delay: 59 * time.Second}})
		path, err := c.Ensure(context.Background(), sourceFor(data), nil)
		if err != nil {
			t.Fatalf("Ensure: %v", err)
		}
		if got := readFile(t, path); !bytes.Equal(got, data) {
			t.Errorf("cached content differs")
		}
	})
}
