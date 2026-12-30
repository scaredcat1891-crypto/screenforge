package screenforge

import (
	"context"
	"errors"
	"image"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Every grab waits for a reply from the test. The next grab signals that
// the previous sample has finished processing, including queue eviction.
type gatedSource struct {
	calls         chan chan grabReply
	stop          chan struct{}
	opens, closes atomic.Int32
}

type grabReply struct {
	red byte
	err error
}

func (b *gatedSource) grab() (Surface, error) {
	reply := make(chan grabReply, 1)
	select {
	case b.calls <- reply:
	case <-b.stop:
		return Surface{}, context.Canceled
	}
	select {
	case r := <-reply:
		if r.err != nil {
			return Surface{}, r.err
		}
		pixels := make([]byte, 32*16*4)
		for i := 3; i < len(pixels); i += 4 {
			pixels[i] = 255
		}
		pixels[0] = r.red
		return Surface{Rect: image.Rect(0, 0, 32, 16), Stride: 32 * 4, Pixels: pixels, Format: RGBA}, nil
	case <-b.stop:
		return Surface{}, context.Canceled
	}
}

func (b *gatedSource) close() error {
	b.closes.Add(1)
	return nil
}

func (b *gatedSource) next(t *testing.T) chan<- grabReply {
	t.Helper()
	select {
	case reply := <-b.calls:
		return reply
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for grab")
		return nil
	}
}

func testStream(t *testing.T) (Capturer, *gatedSource) {
	t.Helper()
	b := &gatedSource{calls: make(chan chan grabReply), stop: make(chan struct{})}
	c := newStream(func(Target) (backend, error) {
		b.opens.Add(1)
		return b, nil
	})
	t.Cleanup(func() {
		close(b.stop)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := c.CloseContext(ctx); errors.Is(err, context.DeadlineExceeded) {
			t.Error("stream cleanup stalled")
		}
		if b.opens.Load() != b.closes.Load() {
			t.Errorf("opened %d times, closed %d times", b.opens.Load(), b.closes.Load())
		}
	})
	return c, b
}

func readStreamFrame(t *testing.T, frames <-chan Frame) Frame {
	t.Helper()
	select {
	case f, ok := <-frames:
		if !ok {
			t.Fatal("stream ended before expected frame")
		}
		return f
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for frame")
		return Frame{}
	}
}

func waitStreamEnd(t *testing.T, frames <-chan Frame) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case f, ok := <-frames:
			if !ok {
				return
			}
			f.Release()
		case <-deadline:
			t.Fatal("stream did not terminate")
		}
	}
}

func TestStreamCloseBeforeStart(t *testing.T) {
	c, b := testStream(t)
	if err := c.RequestFull(); !errors.Is(err, ErrNotStarted) {
		t.Fatalf("RequestFull before Start: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Start(context.Background(), Config{}); !errors.Is(err, ErrClosed) {
		t.Fatalf("Start after Close: %v", err)
	}
	if err := c.RequestFull(); !errors.Is(err, ErrClosed) {
		t.Fatalf("RequestFull after Close: %v", err)
	}
	if b.opens.Load() != 0 {
		t.Fatal("closed stream opened a source")
	}
}

func TestStreamBackpressure(t *testing.T) {
	c, b := testStream(t)
	frames, err := c.Start(context.Background(), Config{MinInterval: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if cap(frames) != 1 {
		t.Fatalf("unexpected queue capacity %d", cap(frames))
	}
	if _, err := c.Start(context.Background(), Config{}); !errors.Is(err, ErrStarted) {
		t.Fatalf("second Start: %v", err)
	}
	b.next(t) <- grabReply{red: 1}
	first := readStreamFrame(t, frames)
	defer first.Release()
	if !first.Keyframe || first.Pixels[0] != 1 {
		t.Fatal("missing initial keyframe")
	}

	// Do not consume frames until the fourth sample has been published.
	b.next(t) <- grabReply{red: 2}
	b.next(t) <- grabReply{red: 3}
	b.next(t) <- grabReply{red: 4}
	next := b.next(t)
	latest := readStreamFrame(t, frames)
	defer latest.Release()
	if !latest.Keyframe || latest.Pixels[0] != 4 || latest.Seq != first.Seq+3 || first.Pixels[0] != 1 {
		t.Fatal("eviction must leave a self-contained latest frame and preserve held frames")
	}
	if err := latest.Encode(io.Discard, JPEG{Quality: 70}); err != nil {
		t.Fatal(err)
	}
	if stats := c.Stats(); stats.Captured != 4 || stats.Changed != 4 || stats.Dropped != 2 || stats.LastEncode <= 0 || stats.LastCapture <= 0 {
		t.Fatalf("wrong stats after eviction: %+v", stats)
	}

	next <- grabReply{red: 4}
	next = b.next(t)
	if stats := c.Stats(); stats.Captured != 5 || stats.Changed != 4 || stats.Dropped != 2 || len(frames) != 0 {
		t.Fatalf("unchanged frame was not skipped: %+v", stats)
	}
	next <- grabReply{red: 5}
	delta := readStreamFrame(t, frames)
	defer delta.Release()
	if delta.Keyframe || delta.Pixels[0] != 5 || len(delta.Dirty) != 1 || delta.Dirty[0] != image.Rect(0, 0, 16, 16) {
		t.Fatal("did not resume deltas after successful delivery")
	}
}

func TestStreamGrabError(t *testing.T) {
	c, b := testStream(t)
	frames, err := c.Start(context.Background(), Config{MinInterval: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	b.next(t) <- grabReply{red: 1}
	f := readStreamFrame(t, frames)
	f.Release()
	want := errors.New("source gone")
	b.next(t) <- grabReply{err: want}
	waitStreamEnd(t, frames)
	if err := c.Err(); !errors.Is(err, want) {
		t.Fatalf("lost terminal source error: %v", err)
	}
	if stats := c.Stats(); stats.Captured != 1 || stats.Changed != 1 || stats.Dropped != 0 {
		t.Fatalf("failed grab counted as success: %+v", stats)
	}
}

func TestStreamRequestFullAndCancel(t *testing.T) {
	c, b := testStream(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// A full-frame request must interrupt even a long wait between polls.
	frames, err := c.Start(ctx, Config{MinInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	b.next(t) <- grabReply{red: 17}
	initial := readStreamFrame(t, frames)
	defer initial.Release()
	if err := c.RequestFull(); err != nil {
		t.Fatal(err)
	}
	b.next(t) <- grabReply{red: 17}
	forced := readStreamFrame(t, frames)
	defer forced.Release()
	if !forced.Keyframe || forced.Generation != initial.Generation || forced.Seq <= initial.Seq || forced.Pixels[0] != 17 {
		t.Fatal("request did not force a new keyframe for identical pixels")
	}
	cancel()
	waitStreamEnd(t, frames)
	if err := c.Err(); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("unexpected error after cancellation: %v", err)
	}
	if stats := c.Stats(); stats.Captured != 2 || stats.Changed != 2 || stats.Dropped != 0 {
		t.Fatalf("unexpected stats after cancellation: %+v", stats)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if b.closes.Load() != 1 || initial.Pixels[0] != 17 || forced.Pixels[0] != 17 {
		t.Fatal("cleanup failed or invalidated an outstanding lease")
	}
}

func TestStreamCloseDeadlineAndConcurrentWaiters(t *testing.T) {
	c, b := testStream(t)
	frames, err := c.Start(context.Background(), Config{})
	if err != nil {
		t.Fatal(err)
	}
	blocked := b.next(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := c.CloseContext(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("CloseContext while grab is blocked: %v", err)
	}
	if b.closes.Load() != 0 {
		t.Fatal("closed source while grab still owned it")
	}

	const n = 12
	start := make(chan struct{})
	done := make(chan error, n)
	var ready sync.WaitGroup
	ready.Add(n)
	for i := 0; i < n; i++ {
		go func() {
			ready.Done()
			<-start
			_ = c.Stats()
			_ = c.Err()
			done <- c.Close()
		}()
	}
	ready.Wait()
	close(start)
	blocked <- grabReply{red: 8}
	deadline := time.After(5 * time.Second)
	for i := 0; i < n; i++ {
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("concurrent Close: %v", err)
			}
		case <-deadline:
			t.Fatal("concurrent Close stalled")
		}
	}
	waitStreamEnd(t, frames)
	if b.opens.Load() != 1 || b.closes.Load() != 1 {
		t.Fatalf("source opened %d times, closed %d times", b.opens.Load(), b.closes.Load())
	}
	if err := c.RequestFull(); !errors.Is(err, ErrClosed) {
		t.Fatalf("RequestFull on stopped stream: %v", err)
	}
}
