package screenforge

import (
	"errors"
	"fmt"
	"image"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32       = windows.NewLazySystemDLL("user32.dll")
	gdi32        = windows.NewLazySystemDLL("gdi32.dll")
	createDC     = gdi32.NewProc("CreateCompatibleDC")
	createDIB    = gdi32.NewProc("CreateDIBSection")
	selectObject = gdi32.NewProc("SelectObject")
	deleteObject = gdi32.NewProc("DeleteObject")
	deleteDC     = gdi32.NewProc("DeleteDC")
	bitBlt       = gdi32.NewProc("BitBlt")
	flushGDI     = gdi32.NewProc("GdiFlush")
	getDC        = user32.NewProc("GetDC")
	releaseDC    = user32.NewProc("ReleaseDC")
	printWindow  = user32.NewProc("PrintWindow")
	getRect      = user32.NewProc("GetWindowRect")
	isIconic     = user32.NewProc("IsIconic")
	isHung       = user32.NewProc("IsHungAppWindow")
	sendMessage  = user32.NewProc("SendMessageW")
	getOwner     = user32.NewProc("GetWindowThreadProcessId")
)

func winFailure(op string, e syscall.Errno) error {
	if e == 0 {
		return fmt.Errorf("%w: %s failed", ErrUnavailable, op)
	}
	return fmt.Errorf("%w: %s: %w", ErrUnavailable, op, e)
}

type bitmapInfo struct {
	Size                   uint32
	Width, Height          int32
	Planes, BitCount       uint16
	Compression, SizeImage uint32
	XPels, YPels           int32
	ClrUsed, ClrImportant  uint32
	RGBQuad                uint32
}

// A DIB owns its mapped bytes. The processor copies any pixels it publishes
// before this buffer can be repainted or the bitmap destroyed.
type dib struct {
	dc, bitmap, old uintptr
	width, height   int
	bits            []byte
}

func (d *dib) ensure(w, h int) error {
	if !dimensions(w, h) {
		return ErrInvalidFrame
	}
	if d.width == w && d.height == h {
		return nil
	}
	if err := d.close(); err != nil {
		return err
	}
	dc, _, e := syscall.SyscallN(createDC.Addr(), 0)
	if dc == 0 {
		return winFailure("CreateCompatibleDC", e)
	}
	d.dc = dc
	header := bitmapInfo{Size: 40, Width: int32(w), Height: -int32(h), Planes: 1, BitCount: 32}
	var ptr unsafe.Pointer
	bm, _, e := syscall.SyscallN(createDIB.Addr(), dc, uintptr(unsafe.Pointer(&header)), 0, uintptr(unsafe.Pointer(&ptr)), 0, 0)
	d.bitmap = bm
	if bm == 0 || ptr == nil {
		return errors.Join(winFailure("CreateDIBSection", e), d.close())
	}
	old, _, e := syscall.SyscallN(selectObject.Addr(), dc, bm)
	if old == 0 || old == ^uintptr(0) {
		return errors.Join(winFailure("SelectObject", e), d.close())
	}
	d.old = old
	d.width, d.height = w, h
	d.bits = unsafe.Slice((*byte)(ptr), 4*w*h)
	return nil
}

func (d *dib) close() error {
	var err error
	if d.old != 0 {
		if ok, _, e := syscall.SyscallN(selectObject.Addr(), d.dc, d.old); ok == 0 || ok == ^uintptr(0) {
			err = winFailure("restore bitmap", e)
		}
	}
	// Destroying the DC also removes its selection if restoration failed.
	if d.dc != 0 {
		if ok, _, e := syscall.SyscallN(deleteDC.Addr(), d.dc); ok == 0 {
			err = errors.Join(err, winFailure("DeleteDC", e))
		}
	}
	if d.bitmap != 0 {
		if ok, _, e := syscall.SyscallN(deleteObject.Addr(), d.bitmap); ok == 0 {
			err = errors.Join(err, winFailure("DeleteObject", e))
		}
	}
	*d = dib{}
	return err
}

func (d *dib) surface(r image.Rectangle) Surface {
	return Surface{Rect: r, Stride: d.width * 4, Pixels: d.bits, Format: BGRA}
}

func flush() error {
	if ok, _, e := syscall.SyscallN(flushGDI.Addr()); ok == 0 {
		return winFailure("GdiFlush", e)
	}
	return nil
}

func (d *dib) screen(r image.Rectangle) error {
	if err := d.ensure(r.Dx(), r.Dy()); err != nil {
		return err
	}
	dc, _, e := syscall.SyscallN(getDC.Addr(), 0)
	if dc == 0 {
		return winFailure("GetDC", e)
	}
	err := transfer(d.dc, dc, r)
	if ret, _, code := syscall.SyscallN(releaseDC.Addr(), 0, dc); ret == 0 {
		err = errors.Join(err, winFailure("ReleaseDC", code))
	}
	return err
}

// transfer completes queued writes before the memory DC is read by Go.
func transfer(dst, dc uintptr, r image.Rectangle) error {
	const srccopy, captureblt = 0x00CC0020, 0x40000000
	ok, _, e := syscall.SyscallN(bitBlt.Addr(), dst, 0, 0, uintptr(r.Dx()), uintptr(r.Dy()), dc, uintptr(r.Min.X), uintptr(r.Min.Y), srccopy|captureblt)
	err := flush()

	if ok == 0 {
		return errors.Join(winFailure("BitBlt", e), err)
	}
	return err
}

type windowID struct {
	hwnd        uintptr
	thread, pid uint32
}

func identify(hwnd uintptr) windowID {
	id := windowID{hwnd: hwnd}
	tid, _, _ := syscall.SyscallN(getOwner.Addr(), hwnd, uintptr(unsafe.Pointer(&id.pid)))
	id.thread = uint32(tid)
	return id
}

func windowBounds(id windowID) (image.Rectangle, error) {
	if id.thread == 0 || id.pid == 0 || identify(id.hwnd) != id {
		return image.Rectangle{}, ErrUnavailable
	}
	if iconic, _, _ := syscall.SyscallN(isIconic.Addr(), id.hwnd); iconic != 0 {
		return image.Rectangle{}, ErrUnavailable
	}
	var rect windows.Rect
	if ok, _, e := syscall.SyscallN(getRect.Addr(), id.hwnd, uintptr(unsafe.Pointer(&rect))); ok == 0 {
		return image.Rectangle{}, winFailure("GetWindowRect", e)
	}
	r := image.Rect(int(rect.Left), int(rect.Top), int(rect.Right), int(rect.Bottom))
	if !dimensions(r.Dx(), r.Dy()) {
		return image.Rectangle{}, fmt.Errorf("%w: window bounds %v", ErrInvalidFrame, r)
	}
	return r, nil
}

// PrintWindow is synchronous. Do not retain old pixels if a cooperating
// application draws only part of the window, or paints nothing at all.
func (d *dib) window(id windowID, r image.Rectangle, scratch bool) error {
	if hung, _, _ := syscall.SyscallN(isHung.Addr(), id.hwnd); hung != 0 {
		return fmt.Errorf("%w: window unresponsive", ErrUnavailable)
	}
	w, h := r.Dx(), r.Dy()
	if scratch && dimensions(max(d.width, w), max(d.height, h)) {
		w, h = max(d.width, w), max(d.height, h)
	}
	if err := d.ensure(w, h); err != nil {
		return err
	}
	clear(d.bits)
	const renderFullContent = 2
	if id.pid == windows.GetCurrentProcessId() {
		// PrintWindow can report success without asking a hidden window to draw.
		// An in-process synchronous WM_PRINT keeps the HDC alive until painting
		// has finished, even when the owner takes longer than the caller expects.
		const wmPrint, printFlags = 0x0317, 0x02 | 0x04 | 0x08 | 0x10
		syscall.SyscallN(sendMessage.Addr(), id.hwnd, wmPrint, d.dc, printFlags)
	} else if ok, _, e := syscall.SyscallN(printWindow.Addr(), id.hwnd, d.dc, renderFullContent); ok == 0 {
		return winFailure("PrintWindow", e)
	}
	if err := flush(); err != nil {
		return err
	}
	after, err := windowBounds(id)
	if err != nil {
		return err
	}
	if after != r {
		return errGeometryChanged
	}
	return nil
}
