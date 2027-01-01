package shaper

// This file holds the speed limits of users and a token-bucket limiter for streams that pass
// through this process.
//
// Invariant: all connections of a user, from whatever device, share one UserLimiter. The cap is
// therefore an aggregate: two devices get it together and not each.

import (
	"context"
	"io"
	"net"
	"sync"
	"time"
)

const (
	// burstTime is how much unused capacity a bucket saves up. It is short, so that the measured
	// speed stays close to the cap even over a second.
	burstTime = 50 * time.Millisecond
	// minBurstBytes keeps slow limits from splitting a stream into tiny pieces.
	minBurstBytes = 4 << 10

	bitsPerMbit = 1_000_000
)

// UserLimit is the aggregate speed limit of one user on a node, in bits per second. Upload is
// what the devices of the user send, download what they receive; 0 means no limit.
type UserLimit struct {
	UserID      string `json:"user_id"`
	UploadBps   int64  `json:"upload_bps"`
	DownloadBps int64  `json:"download_bps"`
}

// LimitFromMbps returns a limit of the same rate in both directions.
func LimitFromMbps(userID string, mbps int) UserLimit {
	bps := int64(mbps) * bitsPerMbit
	return UserLimit{UserID: userID, UploadBps: bps, DownloadBps: bps}
}

// Bucket is a token bucket that counts bytes. It is safe for concurrent use; everybody who waits
// on the same bucket shares its rate.
type Bucket struct {
	mu     sync.Mutex
	rate   float64 // bytes per second; 0 means unlimited
	burst  float64
	tokens float64 // negative while bytes have been granted in advance
	last   time.Time
}

// setRate changes the rate in bits per second. Open connections follow at once.
func (b *Bucket) setRate(bps int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	rate := float64(max(bps, 0)) / 8
	if rate == b.rate {
		return
	}
	b.refill(time.Now()) // the time until now counts with the old rate
	starting := b.rate == 0
	b.rate, b.burst = rate, max(rate*burstTime.Seconds(), minBurstBytes)
	if starting {
		b.tokens = b.burst
	}
	b.tokens = min(b.tokens, b.burst)
}

// refill requires b.mu to be held.
func (b *Bucket) refill(now time.Time) {
	b.tokens = min(b.tokens+now.Sub(b.last).Seconds()*b.rate, b.burst)
	b.last = now
}

// chunk returns how many of n bytes a stream should move at once. Without this bound, one large
// write would take the turn of all other connections of the user.
func (b *Bucket) chunk(n int) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.rate == 0 {
		return n
	}
	return min(n, int(b.burst))
}

// Wait takes n bytes out of the bucket and blocks until the rate allows them, or ctx ends. The
// bytes stay counted after an error, because the caller may have moved them already.
func (b *Bucket) Wait(ctx context.Context, n int) error {
	b.mu.Lock()
	var delay time.Duration
	if b.rate > 0 && n > 0 {
		b.refill(time.Now())
		// Going into debt instead of waiting for enough tokens serves the waiters in order and
		// never starves a large request.
		b.tokens -= float64(n)
		if b.tokens < 0 {
			delay = time.Duration(-b.tokens / b.rate * float64(time.Second))
		}
	}
	b.mu.Unlock()
	if delay <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// UserLimiter is the pair of buckets that all connections of one user share.
type UserLimiter struct {
	Upload, Download Bucket
}

// Conn limits a connection from a device of the user: reading from it is upload, writing to it
// is download. Close also ends a wait for bandwidth; deadlines apply to the network only.
func (l *UserLimiter) Conn(conn net.Conn) net.Conn {
	ctx, cancel := context.WithCancel(context.Background())
	return &limitedConn{
		Conn: conn, cancel: cancel,
		reader: NewReader(ctx, conn, &l.Upload), writer: NewWriter(ctx, conn, &l.Download),
	}
}

type limitedConn struct {
	net.Conn
	reader io.Reader
	writer io.Writer
	cancel context.CancelFunc
}

func (c *limitedConn) Read(p []byte) (int, error)  { return c.reader.Read(p) }
func (c *limitedConn) Write(p []byte) (int, error) { return c.writer.Write(p) }

func (c *limitedConn) Close() error {
	c.cancel()
	return c.Conn.Close()
}

type limitedReader struct {
	ctx    context.Context
	r      io.Reader
	bucket *Bucket
}

// NewReader returns a reader that takes every byte it reads out of the bucket.
func NewReader(ctx context.Context, r io.Reader, bucket *Bucket) io.Reader {
	return &limitedReader{ctx, r, bucket}
}

func (l *limitedReader) Read(p []byte) (int, error) {
	n, err := l.r.Read(p[:l.bucket.chunk(len(p))])
	// Pay afterwards, as only now the number of bytes is known. The delay keeps the sender back
	// through the flow control of the connection.
	if waitErr := l.bucket.Wait(l.ctx, n); err == nil {
		err = waitErr
	}
	return n, err
}

type limitedWriter struct {
	ctx    context.Context
	w      io.Writer
	bucket *Bucket
}

// NewWriter returns a writer that takes every byte out of the bucket before it writes it.
func NewWriter(ctx context.Context, w io.Writer, bucket *Bucket) io.Writer {
	return &limitedWriter{ctx, w, bucket}
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	written := 0
	for {
		n := l.bucket.chunk(len(p) - written)
		if err := l.bucket.Wait(l.ctx, n); err != nil {
			return written, err
		}
		n, err := l.w.Write(p[written : written+n])
		written += n
		if err != nil || written == len(p) {
			return written, err
		}
	}
}

// UserLimits is the registry of the speed limits on a node. The zero value is ready to use and
// limits nobody. It is safe for concurrent use.
type UserLimits struct {
	mu     sync.Mutex // guards the fields below; taken before the lock of a bucket
	limits map[string]UserLimit
	// limiters are never removed: a connection may outlive a limit, and a second limiter for the
	// same user would give that user the cap twice. Their number is bounded by that of the users.
	limiters map[string]*UserLimiter
}

// Set replaces all limits. Users who are not in the list become unlimited.
func (r *UserLimits) Set(limits []UserLimit) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.limits = make(map[string]UserLimit, len(limits))
	for _, l := range limits {
		if l.UploadBps > 0 || l.DownloadBps > 0 {
			r.limits[l.UserID] = l
		}
	}
	for id, limiter := range r.limiters {
		limiter.apply(r.limits[id])
	}
}

func (l *UserLimiter) apply(limit UserLimit) {
	l.Upload.setRate(limit.UploadBps)
	l.Download.setRate(limit.DownloadBps)
}

// For returns the limiter that all connections of the user must share. It is never nil and
// follows later calls of Set.
func (r *UserLimits) For(userID string) *UserLimiter {
	r.mu.Lock()
	defer r.mu.Unlock()
	limiter := r.limiters[userID]
	if limiter == nil {
		limiter = &UserLimiter{}
		limiter.apply(r.limits[userID])
		if r.limiters == nil {
			r.limiters = make(map[string]*UserLimiter)
		}
		r.limiters[userID] = limiter
	}
	return limiter
}

// snapshot returns the limits by user ID. Set replaces the map as a whole, so it can be shared.
func (r *UserLimits) snapshot() map[string]UserLimit {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.limits
}
