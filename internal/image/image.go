// Package image downloads, verifies and caches the VM base image.
//
// A cache entry is keyed by the expected SHA-512 digest of the image, not by
// its URL, so the same image fetched from a different mirror is a cache hit
// and an image published under an unchanged URL with different content is
// a different entry. Inside the cache directory an entry consists of
//
//	<digest>          the verified image
//	<digest>.partial  an incomplete or unverified download
//
// where <digest> is the lower-case hexadecimal SHA-512 digest. A file is
// only ever renamed to <digest> after its content has been verified.
package image

import (
	"context"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ErrChecksumMismatch reports that downloaded data did not match the expected
// SHA-512 digest. The data is discarded.
var ErrChecksumMismatch = errors.New("image checksum mismatch")

const (
	// progressInterval is the minimum time between two progress reports.
	progressInterval = 100 * time.Millisecond
	// idleTimeout is how long a download may go without receiving any data
	// before it is aborted.
	idleTimeout = time.Minute
)

// errStalled reports that a download was aborted after idleTimeout without
// data.
var errStalled = fmt.Errorf("no data received for %v", idleTimeout)

// Source identifies an image: where to download it, its expected SHA-512
// digest in hexadecimal and, if known, its size.
type Source struct {
	URL    string
	SHA512 string
	Size   int64 // in bytes; 0 means unknown
}

// Cache stores verified images in a directory. It is safe for concurrent use
// within one process; it does not coordinate with other processes using the
// same directory.
type Cache struct {
	dir    string
	client *http.Client

	mu    sync.Mutex
	locks map[string]chan struct{} // per digest; a buffered send holds the lock
}

// New returns a Cache rooted at dir that downloads with client. A nil
// client is allowed but makes every download fail with an error.
func New(dir string, client *http.Client) *Cache {
	return &Cache{dir: dir, client: client, locks: make(map[string]chan struct{})}
}

// Ensure returns the local path of the verified image described by src,
// downloading it first if necessary. An image already in the cache is
// returned without any HTTP request.
//
// An interrupted download is resumed with an HTTP range request on the next
// call; if the server cannot continue it, the download starts over. When
// the downloaded data does not match src.SHA512, it is deleted and the
// error wraps ErrChecksumMismatch. When ctx is cancelled, Ensure returns
// promptly with an error wrapping ctx.Err() and keeps the partial download.
// Concurrent calls for the same image wait for each other.
//
// If progress is not nil, it is called with the number of bytes of the image
// downloaded so far and the total size, or -1 if the size is unknown. It is
// called when the transfer starts, at most once per 100 ms while it runs,
// and when it ends.
func (c *Cache) Ensure(ctx context.Context, src Source, progress func(done, total int64)) (string, error) {
	digest, err := parseDigest(src.SHA512)
	if err != nil {
		return "", err
	}
	final := filepath.Join(c.dir, digest)
	partial := final + ".partial"
	unlock, err := c.lock(ctx, digest)
	if err != nil {
		return "", err
	}
	defer unlock()
	if ok, err := verifyFile(ctx, final, digest); err != nil {
		return "", err
	} else if ok {
		return final, nil
	}
	if c.client == nil {
		return "", errors.New("download image: no HTTP client configured")
	}
	if err := os.MkdirAll(c.dir, 0o755); err != nil {
		return "", fmt.Errorf("create image cache: %w", err)
	}
	if err := c.download(ctx, src, digest, partial, progress); err != nil {
		return "", fmt.Errorf("download %s: %w", src.URL, err)
	}
	if err := os.Rename(partial, final); err != nil {
		return "", fmt.Errorf("store image: %w", err)
	}
	return final, nil
}

// parseDigest validates a hexadecimal SHA-512 digest and returns it in lower
// case.
func parseDigest(s string) (string, error) {
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != sha512.Size {
		return "", fmt.Errorf("invalid SHA-512 digest %q: want %d hexadecimal characters", s, 2*sha512.Size)
	}
	return hex.EncodeToString(b), nil
}

// download completes the partial file at path from src.URL, resuming from its
// current size when the server supports range requests, and verifies the
// result against digest. Bad data is removed; on other errors the partial
// file is kept so that a later call can resume.
func (c *Cache) download(ctx context.Context, src Source, digest, path string, progress func(done, total int64)) error {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	if src.Size > 0 && size > src.Size {
		size = 0 // cannot be a prefix of the image
	}
	h := sha512.New()
	hashed := int64(0) // h holds the digest of the first hashed bytes of f
	for {
		p, n, err := c.transfer(ctx, src, f, h, &hashed, size, progress)
		if err != nil {
			return err
		}
		if p.restart {
			size = 0
			continue
		}
		if p.complete {
			// The partial file already holds the whole image, for example
			// because an earlier call stopped before renaming it.
			if hashed != size {
				h.Reset()
				if err := hashPrefix(ctx, h, f, size); err != nil {
					return err
				}
				hashed = size
			}
			if hex.EncodeToString(h.Sum(nil)) == digest {
				return f.Close()
			}
			size = 0 // corrupted: download again
			continue
		}
		if p.end >= 0 && n < p.end {
			return fmt.Errorf("response ended at byte %d, want %d", n, p.end)
		}
		if p.total >= 0 && n < p.total {
			// The server sent only part of the rest; ask for more.
			if n <= size {
				return fmt.Errorf("server sent no data after byte %d", size)
			}
			size = n
			continue
		}
		break
	}
	if err := f.Close(); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != digest {
		_ = os.Remove(path)
		return ErrChecksumMismatch
	}
	return nil
}

// transfer requests the image from offset size on and, unless the answer
// is that the partial file is complete or must be restarted, writes the
// response into f with receive. It returns the answer and the new size of
// f. The request is aborted if no data arrives for idleTimeout.
func (c *Cache) transfer(ctx context.Context, src Source, f *os.File, h hash.Hash, hashed *int64, size int64, progress func(done, total int64)) (_ part, _ int64, err error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	idle := time.AfterFunc(idleTimeout, func() { cancel(errStalled) })
	defer idle.Stop()
	defer func() {
		if err != nil && context.Cause(ctx) == errStalled {
			err = errStalled
		}
	}()

	p, err := c.get(ctx, src.URL, size)
	if err != nil || p.body == nil {
		return p, size, err
	}
	if src.Size > 0 {
		if p.total >= 0 && p.total != src.Size {
			p.body.Close()
			return part{}, 0, fmt.Errorf("server reports size %d, want %d", p.total, src.Size)
		}
		p.total = src.Size
	}
	n, err := c.receive(ctx, f, h, hashed, p, &progressWriter{report: progress, idle: idle})
	return p, n, err
}

// receive writes the body of p into f at p.start, discarding anything after
// it, and returns the new size of f. h and *hashed track the digest of the
// first *hashed bytes of f.
func (c *Cache) receive(ctx context.Context, f *os.File, h hash.Hash, hashed *int64, p part, pw *progressWriter) (int64, error) {
	defer p.body.Close()
	if err := f.Truncate(p.start); err != nil {
		return 0, err
	}
	if *hashed != p.start {
		h.Reset()
		*hashed = 0
		if err := hashPrefix(ctx, h, f, p.start); err != nil {
			return 0, err
		}
		*hashed = p.start
	}
	if _, err := f.Seek(p.start, io.SeekStart); err != nil {
		return 0, err
	}
	pw.done, pw.total = p.start, p.total
	pw.emit()
	var body io.Reader = p.body
	end := p.end
	if end < 0 {
		end = p.total
	}
	if end >= 0 {
		body = io.LimitReader(p.body, end-p.start)
	}
	n, err := io.Copy(io.MultiWriter(f, h, pw), body)
	*hashed += n
	if err == nil && end >= 0 {
		// Anything after the expected end is discarded unread.
		if m, _ := p.body.Read(make([]byte, 1)); m > 0 {
			err = fmt.Errorf("server sent more than %d bytes", end)
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, err
	}
	pw.emit()
	return p.start + n, nil
}

// part describes the answer to a request for the image from some offset on.
type part struct {
	body  io.ReadCloser // the data, open unless complete or restart is set
	start int64         // position of the first byte of body in the image
	end   int64         // position after the last byte of body, -1 if unknown
	total int64         // size of the image, -1 if unknown

	complete bool // the requested offset is the end of the image
	restart  bool // the server cannot continue at offset; start over
}

// get requests url, asking for the bytes from offset on when offset is
// positive. A server may ignore the range and send the whole image.
func (c *Cache) get(ctx context.Context, url string, offset int64) (part, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return part{}, err
	}
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return part{}, err
	}
	switch {
	case resp.StatusCode == http.StatusOK:
		return part{body: resp.Body, start: 0, end: resp.ContentLength, total: resp.ContentLength}, nil
	case resp.StatusCode == http.StatusPartialContent:
		first, last, total, err := parseContentRange(resp.Header.Get("Content-Range"))
		if err != nil {
			resp.Body.Close()
			return part{}, err
		}
		if first > offset {
			resp.Body.Close()
			return part{}, fmt.Errorf("response starts at byte %d, want at most %d", first, offset)
		}
		return part{body: resp.Body, start: first, end: last + 1, total: total}, nil
	case offset > 0 && resp.StatusCode == http.StatusRequestedRangeNotSatisfiable:
		resp.Body.Close()
		var total int64
		_, err := fmt.Sscanf(resp.Header.Get("Content-Range"), "bytes */%d", &total)
		return part{complete: err == nil && total == offset, restart: err != nil || total != offset}, nil
	default:
		resp.Body.Close()
		return part{}, fmt.Errorf("unexpected status %s", resp.Status)
	}
}

// progressWriter counts the bytes written through it and reports them to
// report, if not nil, at most once per progressInterval. Each write also
// restarts the idle timer.
type progressWriter struct {
	report      func(done, total int64)
	idle        *time.Timer
	done, total int64
	last        time.Time
}

// Write counts b and reports progress if progressInterval has passed since
// the last report. It never fails.
func (p *progressWriter) Write(b []byte) (int, error) {
	p.done += int64(len(b))
	p.idle.Reset(idleTimeout)
	if time.Since(p.last) >= progressInterval {
		p.emit()
	}
	return len(b), nil
}

// emit reports the current progress unconditionally.
func (p *progressWriter) emit() {
	if p.report == nil {
		return
	}
	p.last = time.Now()
	p.report(p.done, p.total)
}

// lock waits until no other Ensure call in this process works on the entry
// for digest, or until ctx is done. It returns the function that releases
// the entry.
func (c *Cache) lock(ctx context.Context, digest string) (func(), error) {
	c.mu.Lock()
	ch, ok := c.locks[digest]
	if !ok {
		ch = make(chan struct{}, 1)
		c.locks[digest] = ch
	}
	c.mu.Unlock()
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// verifyFile reports whether the file at path exists and has the SHA-512
// digest digest. A file with different content is removed.
func verifyFile(ctx context.Context, path, digest string) (bool, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("verify cached image: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return false, fmt.Errorf("verify cached image: %w", err)
	}
	h := sha512.New()
	if err := hashPrefix(ctx, h, f, info.Size()); err != nil {
		return false, fmt.Errorf("verify cached image: %w", err)
	}
	if hex.EncodeToString(h.Sum(nil)) == digest {
		return true, nil
	}
	f.Close() // Windows cannot remove an open file
	if err := os.Remove(path); err != nil {
		return false, fmt.Errorf("remove corrupted cached image: %w", err)
	}
	return false, nil
}

// hashPrefix writes the first n bytes of f to h. It checks ctx between
// chunks so that hashing a large file stops promptly on cancellation. It
// leaves the file offset at n.
func hashPrefix(ctx context.Context, h hash.Hash, f *os.File, n int64) error {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	buf := make([]byte, 1<<20)
	for n > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		m, err := f.Read(buf[:min(int64(len(buf)), n)])
		h.Write(buf[:m])
		n -= int64(m)
		if err == io.EOF && n > 0 {
			return io.ErrUnexpectedEOF
		}
		if err != nil && err != io.EOF {
			return err
		}
	}
	return nil
}

// parseContentRange parses the value of a Content-Range header of a 206
// response, "bytes first-last/total", where total may be "*" (reported as
// -1).
func parseContentRange(s string) (first, last, total int64, err error) {
	bad := fmt.Errorf("invalid Content-Range %q", s)
	spec, ok := strings.CutPrefix(s, "bytes ")
	if !ok {
		return 0, 0, 0, bad
	}
	rng, size, ok := strings.Cut(spec, "/")
	if !ok {
		return 0, 0, 0, bad
	}
	a, b, ok := strings.Cut(rng, "-")
	if !ok {
		return 0, 0, 0, bad
	}
	if first, err = strconv.ParseInt(a, 10, 64); err != nil {
		return 0, 0, 0, bad
	}
	if last, err = strconv.ParseInt(b, 10, 64); err != nil {
		return 0, 0, 0, bad
	}
	total = -1
	if size != "*" {
		if total, err = strconv.ParseInt(size, 10, 64); err != nil {
			return 0, 0, 0, bad
		}
	}
	if first < 0 || last < first || (total >= 0 && last >= total) {
		return 0, 0, 0, bad
	}
	return first, last, total, nil
}
