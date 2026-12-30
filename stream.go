package screenforge

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/scaredcat1891-crypto/screenforge/internal/clock"
)

// All backend operations, including open and close, run on the same thread.
// A grabbed surface is borrowed until the next grab or close.
type backend interface {
	grab() (Surface, error)
	close() error
}

// A resize during painting invalidates that sample, not the stream.
var errGeometryChanged = errors.New("screenforge: geometry changed during paint")

type stream struct {
	ownThread         bool
	open              func(Target) (backend, error)
	m                 *metrics
	mu                sync.Mutex
	started, stopped  bool
	terminal, cleanup error
	cancel            context.CancelFunc
	force, done       chan struct{}
}

// New constructs a single-use native capturer. On unsupported platforms it
// returns ErrUnsupported. NewProcessor is available on all platforms.
func New() (Capturer, error) {
	if !nativeSupported {
		return nil, ErrUnsupported
	}
	c := newStream(openNative)
	c.ownThread = true
	return c, nil
}

func newStream(open func(Target) (backend, error)) *stream {
	return &stream{open: open, m: new(metrics), done: make(chan struct{}), force: make(chan struct{}, 1)}
}

func validTarget(t Target) bool {
	switch t.Kind {
	case KMonitor:
		return t.Index >= AllMonitors && t.HWND == 0 && t.Desktop == ""
	case KWindow:
		return t.HWND != 0 && t.Desktop == "" && t.Index == 0
	case KDesktop:
		return t.Desktop != "" && !strings.ContainsAny(t.Desktop, "\\\x00") && t.HWND == 0 && t.Index == 0
	}
	return false
}

func (c *stream) Start(ctx context.Context, cfg Config) (<-chan Frame, error) {
	if ctx == nil || cfg.MinInterval < 0 || !validTarget(cfg.Target) {
		return nil, ErrInvalidConfig
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p, err := NewProcessor(cfg)
	if err != nil {
		return nil, err
	}
	if cfg.MinInterval == 0 {
		cfg.MinInterval = 33 * time.Millisecond
	}
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return nil, ErrClosed
	}
	if c.started {
		c.mu.Unlock()
		return nil, ErrStarted
	}
	c.started = true
	parent := ctx
	ctx, c.cancel = context.WithCancel(parent)
	c.mu.Unlock()
	out := make(chan Frame, 1)
	ready := make(chan error, 1)
	go c.run(ctx, cfg, p, out, ready)
	select {
	case err := <-ready:
		if err != nil {
			return nil, err
		}
		return out, nil
	case <-parent.Done():
		// Only the caller's cancellation can supersede an open result.
		// A terminal grab error is reported by Err even if it happens before
		// the caller starts reading the channel.
		return nil, parent.Err()
	}
}

func (c *stream) run(ctx context.Context, cfg Config, p *Processor, out chan Frame, ready chan<- error) {
	if c.ownThread {
		// USER can initialize a per-thread message queue. Keep that state out
		// of the runtime pool by letting the locked OS thread exit with run.
		runtime.LockOSThread()
	}
	b, err := c.open(cfg.Target)
	ready <- err
	var cleanup error
	if err == nil {
		err = c.capture(ctx, cfg.MinInterval, p, b, out)
		cleanup = b.close()
	}
	c.mu.Lock()
	c.terminal, c.cleanup = err, cleanup
	c.stopped = true
	c.cancel()
	select {
	case f := <-out:
		f.Release()
	default:
	}
	close(out)
	close(c.done)
	c.mu.Unlock()
}

func (c *stream) capture(ctx context.Context, minDelay time.Duration, p *Processor, b backend, out chan Frame) error {
	delay := minDelay
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-c.force:
			p.RequestFull()
		case <-timer.C:
		}
		if ctx.Err() != nil {
			return nil
		}
		sampleTime := time.Now()
		start := clock.Now()
		s, err := b.grab()
		if ctx.Err() != nil {
			return nil
		}
		if err == errGeometryChanged {
			delay = minDelay
			timer.Reset(minDelay)
			continue
		}
		if err != nil {
			return err
		}
		f, changed, err := p.process(s, sampleTime, true)
		c.m.capture.Store(int64(clock.Since(start)))
		if err != nil {
			return err
		}
		c.m.captured.Add(1)
		if changed {
			delay = minDelay
			f.metrics = c.m
			c.m.changed.Add(1)
			// We are the only sender. If the receiver got there first, the send
			// below still fits. After an eviction the receiver lacks the delta base.
			select {
			case old := <-out:
				old.Release()
				c.m.dropped.Add(1)
				f.Keyframe, f.Dirty = true, nil
			default:
			}
			out <- f
		} else if delay < 250*time.Millisecond {
			delay = min(2*delay, 250*time.Millisecond)
		}
		timer.Reset(max(0, delay-clock.Since(start)))
	}
}

func (c *stream) RequestFull() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return ErrClosed
	}
	if !c.started {
		return ErrNotStarted
	}
	select {
	case c.force <- struct{}{}:
	default:
	}
	return nil
}

func (c *stream) Stats() Stats {
	m := c.m
	// Load dependent counters first to preserve Dropped <= Changed <= Captured.
	dropped, changed, captured := m.dropped.Load(), m.changed.Load(), m.captured.Load()
	return Stats{Captured: captured, Changed: changed, Dropped: dropped,
		LastCapture: time.Duration(m.capture.Load()), LastEncode: time.Duration(m.encode.Load())}
}

func (c *stream) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return errors.Join(c.terminal, c.cleanup)
}

func (c *stream) Close() error { return c.CloseContext(context.Background()) }

func (c *stream) CloseContext(ctx context.Context) error {
	if ctx == nil {
		return ErrInvalidConfig
	}
	c.mu.Lock()
	if !c.stopped {
		c.stopped = true
		if c.started {
			c.cancel()
		} else {
			close(c.done)
		}
	}
	c.mu.Unlock()
	select {
	case <-c.done:
		return c.cleanup
	case <-ctx.Done():
		return ctx.Err()
	}
}
