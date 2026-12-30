// Package screenforge captures local Windows surfaces and processes caller-owned
// images. The pixel pipeline and encoders are portable and require no cgo.
package screenforge

import (
	"context"
	"errors"
	"image"
	"sync/atomic"
	"time"
)

// Kind selects how a Target is interpreted.
type Kind uint8

const (
	KMonitor Kind = iota
	KDesktop
	KWindow
)

// AllMonitors selects the virtual screen, including negative origins.
const AllMonitors = -1

// Target describes a single stream. Monitor 0 is primary. A named desktop
// must belong to the current window station. HWND denotes a local window.
type Target struct {
	Kind    Kind
	Index   int
	Desktop string
	HWND    uintptr
}

// PixelFormat specifies the byte order of the four premultiplied channels.
type PixelFormat uint8

const (
	RGBA PixelFormat = iota
	BGRA
)

// Config sets the target, independent output limits (zero means unbounded),
// minimum poll interval (default 33 ms), tile side (default 16) and byte order.
// Static input is polled less often, up to 250 ms or MinInterval if greater.
type Config struct {
	Target              Target
	MaxWidth, MaxHeight int
	MinInterval         time.Duration
	DirtyCell           int
	PixelFormat         PixelFormat
}

// Frame owns a complete image, even for deltas. Rect.Min is the original
// physical origin, Rect.Size is the output size. Dirty is local to the image.
// A keyframe replaces the whole image. Black is diagnostic, as black content
// can be intentional. Acquisition failures are returned as errors.
type Frame struct {
	Seq                   uint64
	Timestamp             time.Time
	Generation            uint32
	Rect                  image.Rectangle
	Width, Height, Stride int
	Pixels                []byte
	Keyframe              bool
	Dirty                 []image.Rectangle
	Format                PixelFormat
	Black, Valid          bool
	owner                 *slot
	ticket                uint64
	metrics               *metrics
}

// Release returns pooled storage. Finish all reads (including regions) first.
// Copies of a frame share a lease. Releasing the same lease twice is harmless.
// Do not use any alias of the pixels or dirty list after the first Release.
func (f *Frame) Release() {
	if f == nil {
		return
	}
	s := f.owner
	if s != nil && s.state.CompareAndSwap(f.ticket, f.ticket+1) {
		select {
		case s.free <- s:
		default:
		}
	}
	*f = Frame{}
}

type slot struct {
	state  atomic.Uint64
	pixels []byte
	dirty  []image.Rectangle
	free   chan *slot
}

// Stats is a concurrent snapshot of successful samples, frames produced
// (including forced keyframes), evictions and most recent operation timings.
type Stats struct {
	Captured, Changed, Dropped uint64
	LastCapture, LastEncode    time.Duration
}

type metrics struct {
	captured, changed, dropped atomic.Uint64
	capture, encode            atomic.Int64
}

func (f *Frame) recordEncode(d time.Duration) {
	if f.metrics != nil {
		f.metrics.encode.Store(int64(d))
	}
}

// Capturer owns one stream and supports concurrent control methods. Call
// Close after use. Err reports a terminal source error after the channel closes.
// CloseContext bounds the wait, while cleanup continues on the owning thread.
// Keep window message loops responsive. Do not block the target's UI thread
// waiting for a frame or for Close, as window painting is synchronous.
type Capturer interface {
	Start(ctx context.Context, cfg Config) (<-chan Frame, error)
	RequestFull() error
	Stats() Stats
	Close() error
	CloseContext(context.Context) error
	Err() error
}

var (
	ErrUnsupported   = errors.New("screenforge: native capture unsupported on this platform")
	ErrClosed        = errors.New("screenforge: capturer closed")
	ErrStarted       = errors.New("screenforge: capturer already started")
	ErrNotStarted    = errors.New("screenforge: capturer has not started")
	ErrInvalidConfig = errors.New("screenforge: invalid configuration")
	ErrInvalidFrame  = errors.New("screenforge: invalid frame")
	ErrUnavailable   = errors.New("screenforge: target unavailable")
)
