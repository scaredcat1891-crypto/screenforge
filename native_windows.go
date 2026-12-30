package screenforge

import (
	"errors"
	"fmt"
	"image"
	"slices"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const nativeSupported = true

var (
	setDPI         = user32.NewProc("SetThreadDpiAwarenessContext")
	getMetric      = user32.NewProc("GetSystemMetrics")
	enumMonitors   = user32.NewProc("EnumDisplayMonitors")
	monitorInfo    = user32.NewProc("GetMonitorInfoW")
	openDesktop    = user32.NewProc("OpenDesktopW")
	closeDesktop   = user32.NewProc("CloseDesktop")
	threadDesktop  = user32.NewProc("GetThreadDesktop")
	inputDesktop   = user32.NewProc("OpenInputDesktop")
	userObjectInfo = user32.NewProc("GetUserObjectInformationW")
	enumWindows    = user32.NewProc("EnumDesktopWindows")
	visible        = user32.NewProc("IsWindowVisible")
)

type desktopName [256]uint16

// GetThreadDesktop returns a borrowed handle. OpenDesktop and OpenInputDesktop
// return owned handles. Keep these paths distinct so a borrowed handle is never closed.
func nameOf(h uintptr) (desktopName, error) {
	var name desktopName
	var need uint32
	const uoiName = 2
	ok, _, e := syscall.SyscallN(userObjectInfo.Addr(), h, uoiName, uintptr(unsafe.Pointer(&name)), unsafe.Sizeof(name), uintptr(unsafe.Pointer(&need)))
	if ok == 0 {
		return name, winFailure("desktop name", e)
	}
	return name, nil
}
func threadName(tid uint32) (desktopName, error) {
	h, _, e := syscall.SyscallN(threadDesktop.Addr(), uintptr(tid))
	if h == 0 {
		return desktopName{}, winFailure("GetThreadDesktop", e)
	}
	return nameOf(h)
}
func releaseDesktop(h uintptr) error {
	if ok, _, e := syscall.SyscallN(closeDesktop.Addr(), h); ok == 0 {
		return winFailure("CloseDesktop", e)
	}
	return nil
}

const readObjects = 1

func activeName() (desktopName, error) {
	h, _, e := syscall.SyscallN(inputDesktop.Addr(), 0, 0, readObjects)
	if h == 0 {
		return desktopName{}, winFailure("OpenInputDesktop", e)
	}
	n, err := nameOf(h)
	if releaseErr := releaseDesktop(h); releaseErr != nil {
		return n, errors.Join(err, releaseErr)
	}
	return n, err
}

type native struct {
	target          Target
	dpi, desk       uintptr
	tid             uint32
	window          windowID
	desktop         desktopName
	isolated        bool
	output, scratch dib
	canvas          []byte
	displayList     []image.Rectangle
	windowList      []windowID
	enumError       error
}

func openNative(t Target) (backend, error) {
	if setDPI.Find() != nil {
		return nil, fmt.Errorf("%w: per-monitor DPI awareness", ErrUnsupported)
	}
	// DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2, then V1 on older Windows 10.
	old, _, e := syscall.SyscallN(setDPI.Addr(), ^uintptr(3))
	if old == 0 {
		old, _, e = syscall.SyscallN(setDPI.Addr(), ^uintptr(2))
	}
	if old == 0 {
		return nil, winFailure("SetThreadDpiAwarenessContext", e)
	}
	n := &native{target: t, dpi: old, tid: windows.GetCurrentThreadId()}
	register(n)
	if err := n.init(); err != nil {
		return nil, errors.Join(err, n.close())
	}
	return n, nil
}

func (n *native) init() error {
	t := n.target
	if t.Kind == KWindow {
		n.window = identify(t.HWND)
		if _, err := windowBounds(n.window); err != nil {
			return err
		}
		if n.window.pid == windows.GetCurrentProcessId() {
			return nil
		}
	}
	current, err := threadName(n.tid)
	if err != nil {
		return err
	}
	n.desktop = current
	if t.Kind == KDesktop {
		name, err := windows.UTF16PtrFromString(t.Desktop)
		if err != nil {
			return ErrInvalidConfig
		}
		d, _, e := syscall.SyscallN(openDesktop.Addr(), uintptr(unsafe.Pointer(name)), 0, 0, readObjects)
		if d == 0 {
			return winFailure("OpenDesktop", e)
		}
		n.desk = d
		n.desktop, err = nameOf(d)
		if err != nil {
			return err
		}
		if !strings.EqualFold(t.Desktop, windows.UTF16ToString(n.desktop[:])) {
			return ErrUnavailable
		}
		active, err := activeName()
		if err != nil {
			return err
		}
		// Never use the screen DC as a substitute for an inactive desktop.
		n.isolated = n.desktop != active || n.desktop != current
		if n.isolated {
			return nil
		}
	}
	if t.Kind == KWindow {
		owner, err := threadName(n.window.thread)
		if err != nil {
			return err
		}
		if owner != current {
			return ErrUnavailable
		}
	}
	if err := n.checkActive(); err != nil {
		return err
	}
	if t.Kind == KMonitor {
		_, err = n.monitorBounds(t.Index)
	}
	return err
}

func (n *native) checkActive() error {
	active, err := activeName()
	if err != nil {
		return err
	}
	if active != n.desktop {
		return fmt.Errorf("%w: input desktop changed", ErrUnavailable)
	}
	return nil
}

func (n *native) close() error {
	unregister(n)
	err := errors.Join(n.output.close(), n.scratch.close())
	if n.desk != 0 {
		err = errors.Join(err, releaseDesktop(n.desk))
	}
	if prev, _, e := syscall.SyscallN(setDPI.Addr(), n.dpi); prev == 0 {
		err = errors.Join(err, winFailure("restore DPI", e))
	}
	return err
}

func (n *native) grab() (Surface, error) {
	if n.target.Kind == KWindow {
		if n.window.pid != windows.GetCurrentProcessId() {
			if err := n.checkActive(); err != nil {
				return Surface{}, err
			}
		}
		r, err := windowBounds(n.window)
		if err != nil {
			return Surface{}, err
		}
		if err = n.output.window(n.window, r, false); err != nil {
			return Surface{}, err
		}
		return n.output.surface(r), nil
	}
	if n.isolated {
		return n.composeDesktop()
	}
	if err := n.checkActive(); err != nil {
		return Surface{}, err
	}
	index := n.target.Index
	if n.target.Kind == KDesktop {
		index = AllMonitors
	}
	r, err := n.monitorBounds(index)
	if err != nil {
		return Surface{}, err
	}
	if err = n.output.screen(r); err != nil {
		return Surface{}, err
	}
	if err = n.checkActive(); err != nil {
		return Surface{}, err
	}
	return n.output.surface(r), nil
}

func metric(id uintptr) int {
	n, _, _ := syscall.SyscallN(getMetric.Addr(), id)
	return int(int32(n))
}
func (n *native) monitorBounds(index int) (image.Rectangle, error) {
	var r image.Rectangle
	switch index {
	case AllMonitors:
		origin := image.Pt(metric(76), metric(77))
		r = image.Rectangle{Min: origin, Max: origin.Add(image.Pt(metric(78), metric(79)))}
	case 0:
		r = image.Rect(0, 0, metric(0), metric(1))
	default:
		n.displayList = n.displayList[:0]
		n.enumError = nil
		ok, _, e := syscall.SyscallN(enumMonitors.Addr(), 0, 0, monitorCallback, uintptr(n.tid))
		if n.enumError != nil {
			return r, n.enumError
		}
		if ok == 0 {
			return r, winFailure("EnumDisplayMonitors", e)
		}
		if index < 1 || index > len(n.displayList) {
			return r, fmt.Errorf("%w: monitor %d", ErrUnavailable, index)
		}
		slices.SortFunc(n.displayList, func(a, b image.Rectangle) int {
			if a.Min.X != b.Min.X {
				return a.Min.X - b.Min.X
			}
			return a.Min.Y - b.Min.Y
		})
		r = n.displayList[index-1]
	}
	if !dimensions(r.Dx(), r.Dy()) {
		return r, ErrUnavailable
	}
	return r, nil
}

// Windows callbacks have process lifetime. Register two once, not per stream.
// The synchronous callbacks identify their owning locked thread by an integer.
// No Go pointer is stored in a native handle or retained by the OS.
var (
	registryMu      sync.Mutex
	registry        = make(map[uint32]*native)
	monitorCallback = windows.NewCallback(collectMonitor)
	windowCallback  = windows.NewCallback(collectWindow)
)

func register(n *native)   { registryMu.Lock(); registry[n.tid] = n; registryMu.Unlock() }
func unregister(n *native) { registryMu.Lock(); delete(registry, n.tid); registryMu.Unlock() }
func lookup(tid uintptr) *native {
	registryMu.Lock()
	defer registryMu.Unlock()
	return registry[uint32(tid)]
}
func collectMonitor(h, dc, rect, token uintptr) uintptr {
	n := lookup(token)
	if n == nil {
		return 0
	}
	var info struct {
		Size          uint32
		Monitor, Work windows.Rect
		Flags         uint32
	}
	info.Size = uint32(unsafe.Sizeof(info))
	if ok, _, e := syscall.SyscallN(monitorInfo.Addr(), h, uintptr(unsafe.Pointer(&info))); ok == 0 {
		n.enumError = winFailure("GetMonitorInfo", e)
		return 0
	}
	if info.Flags&1 == 0 {
		m := info.Monitor
		n.displayList = append(n.displayList, image.Rect(int(m.Left), int(m.Top), int(m.Right), int(m.Bottom)))
	}
	return 1
}
func collectWindow(hwnd, token uintptr) uintptr {
	n := lookup(token)
	if n == nil {
		return 0
	}
	id := identify(hwnd)
	if id.pid == windows.GetCurrentProcessId() {
		if ok, _, _ := syscall.SyscallN(visible.Addr(), hwnd); ok != 0 {
			if iconic, _, _ := syscall.SyscallN(isIconic.Addr(), hwnd); iconic == 0 {
				n.windowList = append(n.windowList, id)
			}
		}
	}
	return 1
}

// An inactive desktop need not have a composited framebuffer. Repaint only
// visible top-level windows owned by this process, back to front, onto black.
// An empty desktop is unavailable, never an implicit capture of another target.
func (n *native) composeDesktop() (Surface, error) {
	r, err := n.monitorBounds(AllMonitors)
	if err != nil {
		return Surface{}, err
	}
	n.windowList = n.windowList[:0]
	if ok, _, e := syscall.SyscallN(enumWindows.Addr(), n.desk, windowCallback, uintptr(n.tid)); ok == 0 {
		return Surface{}, winFailure("EnumDesktopWindows", e)
	}
	if len(n.windowList) == 0 {
		return Surface{}, fmt.Errorf("%w: no application windows on desktop", ErrUnavailable)
	}
	stride := r.Dx() * 4
	n.canvas = resize(n.canvas, stride*r.Dy())
	clear(n.canvas)
	painted := false
	for i := len(n.windowList) - 1; i >= 0; i-- {
		id := n.windowList[i]
		bounds, err := windowBounds(id)
		if errors.Is(err, ErrInvalidFrame) {
			continue
		}
		if err != nil {
			return Surface{}, err
		}
		clipped := bounds.Intersect(r)
		if clipped.Empty() {
			continue
		}
		if err = n.scratch.window(id, bounds, true); err != nil {
			return Surface{}, err
		}
		for y := clipped.Min.Y; y < clipped.Max.Y; y++ {
			src := 4 * ((y-bounds.Min.Y)*n.scratch.width + clipped.Min.X - bounds.Min.X)
			dst := (y-r.Min.Y)*stride + 4*(clipped.Min.X-r.Min.X)
			copy(n.canvas[dst:dst+clipped.Dx()*4], n.scratch.bits[src:src+clipped.Dx()*4])
		}
		painted = true
	}
	if !painted {
		return Surface{}, ErrUnavailable
	}
	return Surface{Rect: r, Stride: stride, Pixels: n.canvas, Format: BGRA}, nil
}
