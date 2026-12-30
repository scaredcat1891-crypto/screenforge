package screenforge

import (
	"image"
	"io"
	"os"
	"runtime"
	"slices"
	"sync/atomic"

	"testing"
	"time"

	"github.com/scaredcat1891-crypto/screenforge/internal/clock"
)

// Paint a real, hidden HWND using two deterministic DIBs. All the pixels
// originate in this test. Only the top-left 960x540 differs between paints.
type testPainter struct {
	hwnd    uintptr
	images  [2]dib
	counter atomic.Uint32
	failed  atomic.Bool
}

var activePainter atomic.Pointer[testPainter]

func (p *testPainter) draw(dc uintptr) uintptr {
	src := &p.images[p.counter.Add(1)%2]
	if err := transfer(dc, src.dc, image.Rect(0, 0, 1920, 1080)); err != nil {
		p.failed.Store(true)
	}
	return 1
}

func TestWindowThroughput(t *testing.T) {
	if os.Getenv("SCREENFORGE_THROUGHPUT") != "1" {
		t.Skip("set SCREENFORGE_THROUGHPUT=1")
	}
	w := newTestWindow(t, 0, 1920, 1080)
	painter := &testPainter{hwnd: w.hwnd}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	for i := range painter.images {
		d := &painter.images[i]
		if err := d.ensure(1920, 1080); err != nil {
			t.Fatal(err)
		}
		defer d.close()
		bits := d.bits
		for y := 0; y < 1080; y++ {
			for x := 0; x < 1920; x++ {
				j := 4 * (y*1920 + x)
				value := byte(0)
				if i == 1 && x < 960 && y < 540 {
					value = 0xac
				}
				bits[j] = byte((x^y)/6+(x*y)%17) ^ value
				bits[j+1] = byte(y/3+(x/48)*11) ^ value
				bits[j+2] = byte(x/4+y/8+(x*y)%17) ^ value
				if x%96 < 68 && y%24 < 9 && ((x/3+y/24)^(x/5))&1 != 0 {
					bits[j], bits[j+1], bits[j+2] = 24^value, 35^value, 48^value
				}
			}
		}

	}
	activePainter.Store(painter)
	defer activePainter.Store(nil)
	b, err := openNative(Target{Kind: KWindow, HWND: w.hwnd})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := b.close(); err != nil {
			t.Fatal(err)
		}
	}()
	proc, _ := NewProcessor(Config{})
	enc := JPEG{Quality: 70}
	frame := func(full bool) {
		s, err := b.grab()
		if err != nil || painter.failed.Load() {
			t.Fatalf("draw or grab failed: %v", err)
		}
		f, ok, err := proc.process(s, time.Now(), true)
		if !ok || err != nil {
			t.Fatalf("expected a frame, err=%v", err)
		}
		defer f.Release()
		if !f.Keyframe && (len(f.Dirty) != 1 || f.Dirty[0] != image.Rect(0, 0, 960, 544)) {
			t.Fatalf("unexpected coverage: %v", f.Dirty)
		}
		view := f
		if !full && !f.Keyframe {
			view, err = f.Region(f.Dirty[0])
			if err != nil {
				t.Fatal(err)
			}
		}
		if err := enc.Encode(io.Discard, &view); err != nil {
			t.Fatal(err)
		}
	}
	for _, full := range []bool{false, true} {
		frame(full)
		frame(full)
		var samples [100]time.Duration
		start := clock.Now()
		for i := range samples {
			t0 := clock.Now()
			frame(full)
			samples[i] = clock.Since(t0)
		}
		elapsed := clock.Since(start)
		slices.Sort(samples[:])
		t.Logf("1080p HWND, 25%%, q70, full=%t: %.2f fps, p50=%v p95=%v", full, 100/elapsed.Seconds(), samples[49], samples[94])
	}
}
