# screenforge

**Windows screen capture and portable frame processing in Go** · v0.1.0 · MIT

Screenforge gives authorized support, recording, kiosk and visual regression
tools a stream of pixels. Choose a monitor, the entire virtual screen, a window
or a named desktop. An application can render its own test windows on a private
desktop without activating them or changing the user's input desktop.

The library does no networking, recording to disk, input injection or process
launching. The only module dependency is `golang.org/x/sys`. Native capture
requires Windows 10 version 1607 or later and access to a suitable window
station. Build with Go 1.24 or newer. Production builds can set `CGO_ENABLED=0`.

### Capture one frame

From a checkout, run `go test ./...` and `go run ./cmd/screenbench -n 100`.
The module path is `github.com/scaredcat1891-crypto/screenforge`. The following
function writes a JPEG to a caller-supplied writer. Select a target only after
the user or kiosk operator has authorized capture.

```go
package example

import (
    "context"
    "errors"
    "io"
    "time"

    sf "github.com/scaredcat1891-crypto/screenforge"
)

func Snapshot(ctx context.Context, w io.Writer, target sf.Target) (err error) {
    c, err := sf.New()
    if err != nil {
        return err
    }
    defer func() { err = errors.Join(err, c.Close()) }()
    frames, err := c.Start(ctx, sf.Config{
        Target: target, PixelFormat: sf.RGBA,
        MinInterval: 40 * time.Millisecond, DirtyCell: 16,
    })
    if err != nil {
        return err
    }
    select {
    case <-ctx.Done():
        return ctx.Err()
    case frame, ok := <-frames:
        if !ok {
            return errors.Join(c.Err(), ctx.Err(), io.EOF)
        }
        defer frame.Release()
        return frame.Encode(w, sf.JPEG{Quality: 70})
    }
}
```

| Target expression | Output |
|---|---|
| `sf.Target{}` | Primary monitor, equivalent to `KMonitor` with index zero |
| `sf.Target{Kind: sf.KMonitor, Index: 1}` | First secondary monitor. Secondary monitors are sorted by left edge, then top edge. Indices can change with display topology. |
| `sf.Target{Kind: sf.KMonitor, Index: sf.AllMonitors}` | Bounding rectangle of all monitors, including negative origins and any gaps |
| `sf.Target{Kind: sf.KWindow, HWND: hwnd}` | Whole window including non-client areas, subject to the renderer's cooperation |
| `sf.Target{Kind: sf.KDesktop, Desktop: name}` | Virtual screen on the active desktop, or application-owned window composition on an inactive desktop |

Use one capturer per stream for independent monitor rates. To capture a subset,
open the corresponding indices separately. A capturer is single-use, even
after a failed native open. Invalid configuration is rejected before opening.
Create a new instance for a new session or for recovery from target loss.

## Working with deltas

* Read the channel with a single consumer. Each value carries the entire image.
  `Seq` counts produced frames. A gap indicates skipped delivery. A change of
  source rectangle or input format increments `Generation` and forces a
  keyframe. The first generation and sequence number are both 1.
* Replace the complete image on `Keyframe`. Otherwise update each frame-local
  rectangle in `Dirty`. `RequestFull()` coalesces requests and wakes a sleeping
  stream. An in-flight or queued frame can arrive before the requested frame.
* Dirty cells default to 16×16. Equal rows are skipped, adjacent cells merge
  horizontally and matching runs merge vertically. More than 4,096 regions
  trigger a keyframe to bound metadata. A full-area delta can also be encoded
  as one JPEG.
* `Rect.Min` is the physical source origin. `Rect.Size()` is the output size.
  Use `Pixels[y*Stride+x*4:]` for a local pixel. Output is top-down RGBA or BGRA
  with opaque alpha for native frames. Independent nonzero `MaxWidth` and
  `MaxHeight` limits preserve aspect ratio, round down and never enlarge.
  Downsampling uses nearest neighbor. The native source is still acquired at
  full size. The maximum source plane is 64 Mi pixels, 256 MiB at four bytes
  per pixel, with a maximum dimension of 1,048,576.
* Finish reading the image, its dirty list and all borrowed regions before
  calling `Release()`. Copies of a frame share a lease. Calling Release on a
  stale copy cannot recycle newer pixels. Never use a released alias. Release
  inside the stream loop, including error paths. A frame already received
  remains usable after Close.
* `Black` means every visible RGB component is zero. A black screen can be
  legitimate. `Valid` indicates a successful acquisition with a valid layout.
  Native failures and malformed inputs produce errors. A successful OS paint
  may still contain blank, stale or incomplete content.

### Encode the changed areas

```go
// send must consume the borrowed region before returning. Preserve its
// destination rectangle separately from the JPEG payload.
func EncodeDelta(f *sf.Frame, send func(image.Rectangle, *sf.Frame) error) error {
    if f.Keyframe {
        return send(image.Rect(0, 0, f.Width, f.Height), f)
    }
    for _, r := range f.Dirty {
        view, err := f.Region(r)
        if err != nil {
            return err
        }
        if err = send(r, &view); err != nil {
            return err
        }
    }
    return nil
}
```

The example requires the standard `image` package. `Region` borrows the parent
stride and may contain unrelated pixels in its row padding. Custom encoders
must access exactly `Width*4` visible bytes per row. Do not send the raw backing
slice of a subimage. `JPEG{Quality: 70}.Encode(w, f)` writes a baseline 4:2:0
JPEG using Go's `image/jpeg`. Valid quality settings are 1–100, with 0 selecting
75. RGBA uses a direct image view. BGRA uses pooled conversion space. An
`Encoder` implements `Encode(io.Writer, *Frame) error`. `EncoderFunc` adapts a
function. Encoding is synchronous and must finish before release.

### Compose a patch or supply your own images

`sf.Composite(&frame, patch, image.Pt(x, y))` blends a premultiplied
`*image.RGBA` over an exclusively owned frame. It clips to the frame, updates
Black and extends Dirty when needed. The patch must not share storage with the
destination. The patch affects only this frame. For persistent overlays, apply
them to each relevant frame and refresh any previous location after movement.
A patch arriving while the underlying screen is static can use RequestFull.

On any platform, `p, err := sf.NewProcessor(cfg)` constructs the same processing
pipeline. Supply a borrowed `sf.Surface{Rect: r, Pixels: pix, Stride: stride,
Format: sf.RGBA}` to `f, changed, err := p.Process(surface)`. A false change flag
means there is no lease to release. Input storage may be reused immediately.
Serialize Process and `p.RequestFull()` on one goroutine. Linux and macOS native
capture return `ErrUnsupported`. Processing, composition, encoding and
screenbench run on those platforms.

## Architecture and shutdown

A locked OS thread sets per-monitor DPI awareness, opens the target and owns
all capture resources. Source geometry is checked on each acquisition. A
resize during painting discards the inconsistent sample and schedules a retry.
A top-down 32-bit DIB is reused until geometry changes. The worker flushes
GDI before reading it and restores bitmap selection and DPI state on exit.
The native worker exits [locked to its OS thread](https://pkg.go.dev/runtime#LockOSThread)
so USER message-queue state cannot be inherited by unrelated goroutines.
See Microsoft's [DIB sections](https://learn.microsoft.com/en-us/windows/win32/api/wingdi/nf-wingdi-createdibsection)
and [thread DPI contexts](https://learn.microsoft.com/en-us/windows/win32/api/winuser/nf-winuser-setthreaddpiawarenesscontext).

A private baseline isolates change detection from caller edits. The processor
retains at most two free output slots. The channel holds one pending frame.
On overflow the producer releases the old frame and promotes its replacement
to a keyframe, so a slow consumer always has a usable base. Holding unbounded
numbers of received frames increases memory. Release promptly.

The default minimum poll interval is 33 ms. Consecutive unchanged samples
double the interval up to 250 ms, or the configured minimum if larger.
This reduces idle polling at the cost of wake-up latency. RequestFull can
interrupt the delay. `Stats()` reports successful samples, frames produced
(including forced frames), queued evictions, grab-plus-processing duration and
the most recent timed encode. Only `frame.Encode` on an original captured
frame records `LastEncode`, including writer time. Direct encoder calls and
borrowed regions have no stream timing. Statistics are concurrent estimates.

Cancel the Start context or call `Close()`. Both stop further captures and
discard unsent work. Close waits for resource teardown and reports cleanup
failures. `Err()` includes the terminal source error after the channel closes.
`CloseContext(ctx)` limits the wait. Cleanup proceeds on the worker if the
deadline expires. Go cannot forcibly interrupt a synchronous paint. Keep the
window's message loop responsive and call blocking capture and teardown
operations from a different thread. A hung renderer can delay final cleanup.

## Windows capabilities and boundaries

| Path | Strength | Constraints |
|---|---|---|
| [GDI BitBlt](https://learn.microsoft.com/en-us/windows/win32/api/wingdi/nf-wingdi-bitblt) | Simple CPU-accessible pixels, virtual desktop and layered-window support | Copies the target area on each poll. Occlusion, protected surfaces, overlays, topology changes and mixed adapters can affect results. |
| [PrintWindow](https://learn.microsoft.com/en-us/windows/win32/api/winuser/nf-winuser-printwindow) and WM_PRINT | A cooperating window can render without activation | Synchronous. External HWNDs use PrintWindow on the current input desktop. Same-process HWNDs receive WM_PRINT. Minimized windows are unavailable. Hardware-rendered or noncooperating windows may be blank. |
| [DXGI Desktop Duplication](https://learn.microsoft.com/en-us/windows/win32/direct3ddxgi/desktop-dup-api) | GPU surfaces and OS-provided move and dirty metadata | Requires per-output acquisition, rotation handling, device-loss recovery and potentially GPU readback. Outside v0.1.0. |

A named desktop is a Windows window-station desktop, distinct from a shell
virtual workspace. The inactive path uses [EnumDesktopWindows](https://learn.microsoft.com/en-us/windows/win32/api/winuser/nf-winuser-enumdesktopwindows)
and paints visible, non-minimized top-level windows owned by **this process**
in reverse enumeration order on an opaque black canvas. It never calls
`SwitchDesktop` or substitutes a live monitor for the inactive desktop.
This is useful for controlled test and kiosk windows. Wallpaper, other
processes, system chrome, per-pixel transparency and exact compositor effects
are outside this mode. An empty or inaccessible target returns
`ErrUnavailable`. Composition mode is chosen at open time.

Run capture in the authorized user's session. A service in Session 0 cannot
rely on access to another session's pixels. Disconnected sessions, locked or
secure desktops and protected content have no availability guarantee. The
library does not change window-station permissions, switch sessions or unlock
desktops. Cursor imagery is not explicitly composited. Treat images and
encoded bytes as sensitive and define consent, retention and sharing policy
in the embedding application.

## Tests and performance

On a Windows 10 host limited to four logical CPUs, a 1920×1080 test window
with 25% of pixels changing achieved **73.79 FPS** encoding dirty regions and
**25.52 FPS** encoding the full image at JPEG quality 70. This measures a
cooperative application-owned window with generated content. The synthetic
processor test for the same size and change fraction delivered 95.8 FPS,
with a 46.9 MiB end-of-run working set. Hardware and rendering paths matter.

See [measurements and reproduction commands](BENCHMARKS.md) for all sizes,
scenario definitions, latency percentiles, CPU, RSS and allocations.
Performance varies by image content, renderer, driver and CPU.

```powershell
$env:CGO_ENABLED = "0"
go test ./...
go vet ./...
go run ./cmd/screenbench -n 100 -quality 70
```

The [Go race detector](https://go.dev/doc/articles/race_detector) requires a
compatible C toolchain for the Windows test binary. It adds no dependency to
the library or the release build.

```powershell
$env:CGO_ENABLED = "1"
$env:CC = "clang"
$env:SCREENFORGE_INTEGRATION = "1"
go test -race -count=1 ./...
```

Integration tests create their own windows and a private desktop, and inspect
monitor geometry. A separate opt-in test, `SCREENFORGE_DISPLAY_TEST=1`, reads
live displays into memory. Only enable it on an authorized test system. No
images are written to disk. For release history see [CHANGELOG](CHANGELOG.md).

[MIT license](LICENSE) · Screenforge Contributors
