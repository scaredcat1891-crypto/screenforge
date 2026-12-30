package screenforge

import (
	"context"
	"errors"
	"fmt"
	"image"
	"os"
	"runtime"
	"sync"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	fixtureUser     = windows.NewLazySystemDLL("user32.dll")
	fixtureGDI      = windows.NewLazySystemDLL("gdi32.dll")
	fixtureKernel   = windows.NewLazySystemDLL("kernel32.dll")
	fixtureSetPos   = fixtureUser.NewProc("SetWindowPos")
	fixtureClient   = fixtureUser.NewProc("GetClientRect")
	fixtureFill     = fixtureUser.NewProc("FillRect")
	fixtureBrush    = fixtureGDI.NewProc("GetStockObject")
	fixtureSetColor = fixtureGDI.NewProc("SetDCBrushColor")
	fixtureDefProc  = fixtureUser.NewProc("DefWindowProcW")
	fixtureCallback = windows.NewCallback(fixtureWindowProc)
)

const (
	fixtureColor   = 0x00cc7722 // COLORREF, RGB(34, 119, 204)
	fixtureResize  = 0x8001     // WM_APP+1
	fixtureTimeout = 5 * time.Second
)

// WM_PRINT on this test-owned window works even while it is hidden. Never
// inspect any other window, and never activate or show it on the input desktop.
func fixtureWindowProc(hwnd uintptr, msg uint32, wp, lp uintptr) uintptr {
	switch msg {
	case 0x0317, 0x0318, 0x0014: // WM_PRINT, WM_PRINTCLIENT, WM_ERASEBKGND
		if painter := activePainter.Load(); painter != nil && painter.hwnd == hwnd && msg == 0x0317 {
			return painter.draw(wp)
		}
		var rect windows.Rect
		if ok, _, _ := fixtureClient.Call(hwnd, uintptr(unsafe.Pointer(&rect))); ok == 0 {
			return 0
		}
		brush, _, _ := fixtureBrush.Call(18) // DC_BRUSH
		old, _, _ := fixtureSetColor.Call(wp, fixtureColor)
		ok, _, _ := fixtureFill.Call(wp, uintptr(unsafe.Pointer(&rect)), brush)
		fixtureSetColor.Call(wp, old)
		return ok
	case fixtureResize:
		// SWP_NOMOVE | SWP_NOZORDER | SWP_NOACTIVATE
		ok, _, _ := fixtureSetPos.Call(hwnd, 0, 0, 0, wp, lp, 0x16)
		return ok
	case 0x0002: // WM_DESTROY
		fixtureUser.NewProc("PostQuitMessage").Call(0)
		return 0
	}
	out, _, _ := fixtureDefProc.Call(hwnd, uintptr(msg), wp, lp)
	return out
}

type testWindow struct {
	t    *testing.T
	hwnd uintptr
	once sync.Once
	done chan struct{}
	err  error // read only after done
}

func newTestWindow(t *testing.T, desktop uintptr, width, height int) *testWindow {
	t.Helper()
	w := &testWindow{t: t, done: make(chan struct{})}
	ready := make(chan uintptr)
	go func() {
		w.err = fixtureMessageLoop(desktop, width, height, ready)
		close(w.done)
	}()
	select {
	case w.hwnd = <-ready:
		t.Cleanup(w.close)
	case <-w.done:
		t.Fatalf("window setup failed: %v", w.err)
	}
	return w
}

// A nonzero desktop must be a private, inactive desktop created by the test.
// The caller owns that desktop and keeps it alive until close has returned.
func fixtureMessageLoop(desktop uintptr, width, height int, ready chan<- uintptr) (err error) {
	runtime.LockOSThread()
	// Retire this test thread on exit. A native GUI queue should never end up
	// on a reused worker that later needs to join a different desktop.
	if desktop != 0 {
		// The test window has no input. Avoid creating per-thread IME helpers
		// on the private desktop, which may outlive the GUI message loop.
		windows.NewLazySystemDLL("imm32.dll").NewProc("ImmDisableIME").Call(0)
		prev, _, e := fixtureUser.NewProc("GetThreadDesktop").Call(uintptr(windows.GetCurrentThreadId()))
		if prev == 0 {
			return fmt.Errorf("GetThreadDesktop: %w", e)
		}
		set := fixtureUser.NewProc("SetThreadDesktop")
		if ok, _, e := set.Call(desktop); ok == 0 {
			return fmt.Errorf("SetThreadDesktop: %w", e)
		}
		defer func() {
			if ok, _, e := set.Call(prev); ok == 0 {
				err = errors.Join(err, fmt.Errorf("restore desktop: %w", e))
			}
		}()
	}
	dpi := fixtureUser.NewProc("SetThreadDpiAwarenessContext")
	if dpi.Find() == nil {
		if old, _, _ := dpi.Call(^uintptr(3)); old != 0 {
			defer dpi.Call(old)
		} // per-monitor v2
	}

	var instance windows.Handle
	if e := windows.GetModuleHandleEx(windows.GET_MODULE_HANDLE_EX_FLAG_UNCHANGED_REFCOUNT, nil, &instance); e != nil {
		return e
	}
	name, e := windows.UTF16PtrFromString(fmt.Sprintf("ScreenforgeFixture.%d", windows.GetCurrentThreadId()))
	if e != nil {
		return e
	}
	var class struct { // WNDCLASSEXW
		size, style                        uint32
		proc                               uintptr
		classExtra, windowExtra            int32
		instance, icon, cursor, background uintptr
		menu, name                         *uint16
		smallIcon                          uintptr
	}
	class.size = uint32(unsafe.Sizeof(class))
	class.proc, class.instance, class.name = fixtureCallback, uintptr(instance), name
	atom, _, e := fixtureUser.NewProc("RegisterClassExW").Call(uintptr(unsafe.Pointer(&class)))
	atom = uintptr(uint16(atom))
	if atom == 0 {
		return fmt.Errorf("RegisterClassExW: %w", e)
	}
	defer func() {
		if ok, _, e := fixtureUser.NewProc("UnregisterClassW").Call(atom, uintptr(instance)); ok == 0 {
			err = errors.Join(err, fmt.Errorf("UnregisterClassW: %w", e))
		}
	}()
	style := uintptr(0x80000000) // WS_POPUP, no border or caption
	if desktop != 0 {
		style |= 0x10000000
	} // WS_VISIBLE on the private desktop only
	hwnd, _, e := fixtureUser.NewProc("CreateWindowExW").Call(
		0x08000000, atom, 0, style, 0, 0, uintptr(width), uintptr(height), 0, 0, uintptr(instance), 0) // WS_EX_NOACTIVATE
	if hwnd == 0 {
		return fmt.Errorf("CreateWindowExW: %w", e)
	}
	ready <- hwnd
	var msg struct { // MSG
		hwnd    uintptr
		message uint32
		wp, lp  uintptr
		time    uint32
		x, y    int32
		private uint32
	}
	get := fixtureUser.NewProc("GetMessageW")
	dispatch := fixtureUser.NewProc("DispatchMessageW")
	for {
		r, _, e := get.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		switch int32(r) {
		case -1:
			fixtureUser.NewProc("DestroyWindow").Call(hwnd)
			return fmt.Errorf("GetMessageW: %w", e)
		case 0:
			return nil
		}
		dispatch.Call(uintptr(unsafe.Pointer(&msg)))
	}
}

func (w *testWindow) resize(width, height int) {
	w.t.Helper()
	var result uintptr
	ok, _, e := fixtureUser.NewProc("SendMessageTimeoutW").Call(w.hwnd, fixtureResize, uintptr(width), uintptr(height),
		3, uintptr(fixtureTimeout/time.Millisecond), uintptr(unsafe.Pointer(&result)))
	if ok == 0 || result == 0 {
		w.t.Fatalf("resize %dx%d failed: %v", width, height, e)
	}
}

func (w *testWindow) close() {
	w.once.Do(func() {
		select {
		case <-w.done:
		default:
			if ok, _, e := fixtureUser.NewProc("PostMessageW").Call(w.hwnd, 0x0010, 0, 0); ok == 0 {
				w.t.Errorf("post WM_CLOSE: %v", e)
			}
		}
		select {
		case <-w.done:
			if w.err != nil {
				w.t.Error(w.err)
			}
		case <-time.After(fixtureTimeout):
			w.t.Error("test window failed to close")
		}
	})
}

func fixtureCapture(t *testing.T, w *testWindow) (Capturer, <-chan Frame) {
	t.Helper()
	c, err := New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), fixtureTimeout)
		defer cancel()
		if err := c.CloseContext(ctx); err != nil {
			t.Error(err)
		}
	})
	frames, err := c.Start(t.Context(), Config{Target: Target{Kind: KWindow, HWND: w.hwnd}, MinInterval: 16 * time.Millisecond, PixelFormat: RGBA})
	if err != nil {
		t.Fatal(err)
	}
	return c, frames
}

func fixtureKeyframe(t *testing.T, c Capturer, frames <-chan Frame, width, height int) (uint64, uint32) {
	t.Helper()
	select {
	case f, ok := <-frames:
		if !ok {
			t.Fatalf("window capture stopped: %v", c.Err())
		}
		defer f.Release()
		if !f.Keyframe || !f.Valid || f.Black || f.Format != RGBA || f.Width != width || f.Height != height ||
			f.Rect.Size() != image.Pt(width, height) || f.Stride < width*4 || len(f.Pixels) < (height-1)*f.Stride+width*4 {
			t.Fatalf("expected valid %dx%d RGBA keyframe, got %v %dx%d stride=%d key=%v valid=%v black=%v",
				width, height, f.Rect, f.Width, f.Height, f.Stride, f.Keyframe, f.Valid, f.Black)
		}
		for _, i := range []int{0, (height/2)*f.Stride + (width/2)*4, (height-1)*f.Stride + (width-1)*4} {
			if got := [4]byte(f.Pixels[i : i+4]); got != [4]byte{0x22, 0x77, 0xcc, 0xff} {
				t.Fatalf("unexpected RGBA at byte %d: %x", i, got)
			}
		}
		return f.Seq, f.Generation
	case <-time.After(fixtureTimeout):
		t.Fatalf("timeout waiting for %dx%d frame: %+v", width, height, c.Stats())
	}
	return 0, 0
}

func TestWindowCapture(t *testing.T) {
	if os.Getenv("SCREENFORGE_INTEGRATION") != "1" {
		t.Skip("set SCREENFORGE_INTEGRATION=1")
	}
	w := newTestWindow(t, 0, 320, 192)
	c, frames := fixtureCapture(t, w)
	seq, gen := fixtureKeyframe(t, c, frames, 320, 192)
	if err := c.RequestFull(); err != nil {
		t.Fatal(err)
	}
	if next, same := fixtureKeyframe(t, c, frames, 320, 192); next <= seq || same != gen {
		t.Fatal("unexpected RequestFull sequence or generation")
	}
	w.resize(473, 215)
	if _, changed := fixtureKeyframe(t, c, frames, 473, 215); changed == gen {
		t.Fatal("resize did not start a new generation")
	}
	w.close()
	deadline := time.After(fixtureTimeout)
	for {
		select {
		case f, ok := <-frames:
			if ok {
				f.Release()
				continue
			}
			if !errors.Is(c.Err(), ErrUnavailable) {
				t.Fatalf("closed HWND: %v", c.Err())
			}
			return
		case <-deadline:
			t.Fatal("stream stayed open after window destruction")
		}
	}
}

type fixtureResources struct {
	gdi, user uintptr
	handles   uint32
	heap      uint64
}

func fixtureUsage(t *testing.T) fixtureResources {
	t.Helper()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	proc := uintptr(windows.CurrentProcess())
	gui := fixtureUser.NewProc("GetGuiResources")
	var r fixtureResources
	r.gdi, _, _ = gui.Call(proc, 0)
	r.user, _, _ = gui.Call(proc, 1)
	if ok, _, e := fixtureKernel.NewProc("GetProcessHandleCount").Call(proc, uintptr(unsafe.Pointer(&r.handles))); ok == 0 {
		t.Fatal(e)
	}
	r.heap = m.HeapAlloc
	return r
}

func TestWindowStress(t *testing.T) {
	// All test-driver USER calls must use one thread as well. Without this,
	// a migrating sender initializes GUI state on unrelated runtime threads.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	opt := os.Getenv("SCREENFORGE_STRESS")
	if opt == "" || opt == "0" {
		t.Skip("set SCREENFORGE_STRESS=1 or a duration such as 10m")
	}
	if opt == "1" {
		opt = "1m"
	}
	duration, err := time.ParseDuration(opt)
	if err != nil || duration <= 0 {
		t.Fatalf("invalid SCREENFORGE_STRESS duration %q", opt)
	}

	w := newTestWindow(t, 0, 320, 192)
	c, frames := fixtureCapture(t, w)
	fixtureKeyframe(t, c, frames, 320, 192)
	sizes := []image.Point{image.Pt(433, 247), image.Pt(640, 360), image.Pt(801, 451), image.Pt(320, 192)}
	cycle := func() {
		t.Helper()
		for _, s := range sizes {
			w.resize(s.X, s.Y)
			fixtureKeyframe(t, c, frames, s.X, s.Y)
		}
	}
	// Warm up the message loop and the runtime at each size before sampling.
	for i := 0; i < 16; i++ {
		cycle()
	}
	before := fixtureUsage(t)
	report := 10 * time.Second
	start := time.Now()
	n := 0
	for time.Since(start) < duration || n < 16 {
		cycle()
		n += len(sizes)
		if time.Since(start) >= report {
			t.Logf("%v, %d changes: %+v", report, n, fixtureUsage(t))
			report += 10 * time.Second
		}
	}
	after := fixtureUsage(t)
	t.Logf("%d resizes in %v, process resources before %+v after %+v", n, time.Since(start), before, after)
	// Process-wide counters include the Go runtime and unrelated test workers.
	// Compare steady states at the same size, with slack for ordinary variation.
	if after.gdi > before.gdi+8 || after.user > before.user+8 || after.handles > before.handles+32 || after.heap > before.heap+(32<<20) {
		t.Error("sustained process resource growth during repeated resize")
	}
}

func TestWindowCycles(t *testing.T) {
	if os.Getenv("SCREENFORGE_INTEGRATION") != "1" {
		t.Skip("set SCREENFORGE_INTEGRATION=1")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	w := newTestWindow(t, 0, 320, 192)
	cycle := func() {
		c, err := New()
		if err != nil {
			t.Fatal(err)
		}
		ch, err := c.Start(t.Context(), Config{Target: Target{Kind: KWindow, HWND: w.hwnd}})
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := c.Close(); err != nil {
				t.Fatal(err)
			}
		}()
		fixtureKeyframe(t, c, ch, 320, 192)
	}
	// Warm up USER state on the runtime threads before comparing batches.
	for i := 0; i < 100; i++ {
		cycle()
	}
	before := fixtureUsage(t)
	for i := 0; i < 100; i++ {
		cycle()
	}
	after := fixtureUsage(t)
	t.Logf("100 start/close cycles, before %+v after %+v", before, after)
	if after.gdi > before.gdi+2 || after.user > before.user+8 || after.handles > before.handles+32 {
		t.Fatal("process resources grew across repeated capture sessions")
	}
}
