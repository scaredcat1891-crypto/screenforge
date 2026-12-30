package screenforge

import (
	"errors"
	"fmt"
	"image"
	"os"
	"runtime"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// This test uses no pixels from the user's desktop. Only the test window
// exists on this newly created desktop. It is never made the input desktop.
func TestInactiveDesktop(t *testing.T) {
	if os.Getenv("SCREENFORGE_INTEGRATION") != "1" {
		t.Skip("set SCREENFORGE_INTEGRATION=1")
	}
	before, err := activeName()
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("ScreenforgeTest-%d-%d", os.Getpid(), time.Now().UnixNano())
	str, err := windows.UTF16PtrFromString(name)
	if err != nil {
		t.Fatal(err)
	}
	create := user32.NewProc("CreateDesktopW")
	const createWindow, enumerate = 2, 0x40
	runtime.LockOSThread()
	prev, _, code := syscall.SyscallN(threadDesktop.Addr(), uintptr(windows.GetCurrentThreadId()))
	if prev == 0 {
		t.Fatal(winFailure("GetThreadDesktop", code))
	}
	desk, _, e := syscall.SyscallN(create.Addr(), uintptr(unsafe.Pointer(str)), 0, 0, 0, readObjects|createWindow|enumerate, 0)
	if desk == 0 {
		t.Fatal(winFailure("CreateDesktop", e))
	}
	if ok, _, code := syscall.SyscallN(user32.NewProc("SetThreadDesktop").Addr(), prev); ok == 0 {
		t.Fatal(winFailure("restore creator desktop", code))
	}
	t.Cleanup(runtime.UnlockOSThread)
	t.Cleanup(func() {
		// The last GUI thread can still be retiring after the loop returns.
		deadline := time.Now().Add(time.Second)
		for {
			err := releaseDesktop(desk)
			if err == nil {
				return
			}
			if !errors.Is(err, windows.ERROR_BUSY) || time.Now().After(deadline) {
				t.Error(err)
				return
			}
			time.Sleep(time.Millisecond)
		}
	})
	w := newTestWindow(t, desk, 192, 128)
	c, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ch, err := c.Start(t.Context(), Config{Target: Target{Kind: KDesktop, Desktop: name}, PixelFormat: BGRA, MinInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	read := func() {
		t.Helper()
		select {
		case f, ok := <-ch:
			if !ok {
				t.Fatalf("desktop stopped: %v", c.Err())
			}
			defer f.Release()
			if !f.Valid || f.Black || !f.Rect.In(image.Rect(-100000, -100000, 100000, 100000)) || !image.Pt(10, 10).In(f.Rect) {
				t.Fatalf("bad desktop: rect=%v, black=%t", f.Rect, f.Black)
			}
			off := (10-f.Rect.Min.Y)*f.Stride + 4*(10-f.Rect.Min.X)
			if px := [4]byte(f.Pixels[off:]); px != [4]byte{0xcc, 0x77, 0x22, 0xff} {
				t.Fatalf("bad BGRA %x", px)
			}
			t.Logf("private desktop %v, generation %d, keyframe %t", f.Rect, f.Generation, f.Keyframe)
		case <-time.After(5 * time.Second):
			t.Fatal("no desktop frame")
		}
	}
	read()
	w.resize(256, 144)
	if err = c.RequestFull(); err != nil {
		t.Fatal(err)
	}
	read()
	if err = c.Close(); err != nil {
		t.Fatal(err)
	}
	w.close()
	after, err := activeName()
	if err != nil || before != after {
		t.Fatalf("input desktop changed: %v", err)
	}
}

func TestMonitorGeometry(t *testing.T) {
	if os.Getenv("SCREENFORGE_INTEGRATION") != "1" {
		t.Skip("set SCREENFORGE_INTEGRATION=1")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	b, err := openNative(Target{Kind: KMonitor})
	if err != nil {
		t.Fatal(err)
	}
	defer b.close()
	n := b.(*native)
	virtual, err := n.monitorBounds(AllMonitors)
	if err != nil {
		t.Fatal(err)
	}
	count := metric(80)
	if count < 1 {
		t.Fatal("missing display")
	}
	for i := 0; i < count; i++ {
		r, err := n.monitorBounds(i)
		if err != nil || r.Empty() || !r.In(virtual) {
			t.Fatalf("display %d: %v inside %v, %v", i, r, virtual, err)
		}
		t.Logf("display %d: %v, virtual %v", i, r, virtual)
	}
	if _, err := n.monitorBounds(count); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unexpected missing monitor result: %v", err)
	}
}

func TestMissingTarget(t *testing.T) {
	for _, target := range []Target{{Kind: KWindow, HWND: ^uintptr(0)}, {Kind: KDesktop, Desktop: fmt.Sprintf("missing-%d", os.Getpid())}} {
		c, err := New()
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.Start(t.Context(), Config{Target: target})
		if !errors.Is(err, ErrUnavailable) {
			t.Fatalf("unexpected error %v", err)
		}
		if err = c.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
