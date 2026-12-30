# Performance and validation · v0.1.0

## Test environment

Measured on 2026-12-30 on Windows 10 build 19045, amd64, AMD Ryzen 5 7500F
(6 cores, 12 logical CPUs), Go 1.26.12. The throughput runs inherited a
four-logical-CPU process affinity mask of 0xF and used `GOMAXPROCS=4`.
This is a constrained desktop host. Performance on a four-vCPU guest can
differ. The binaries used `CGO_ENABLED=0`, without race instrumentation.
All images come from test fixtures. No network, file output of images,
physical monitor readback or disconnected session was benchmarked.

## Real window, generated content

A hidden 1920×1080 popup owned by the test answers WM_PRINT. A real Windows
message loop blits alternating memory bitmaps into the capture DIB. Only the
top-left 960×540 pixels differ. Merging 16-pixel tiles yields one 960×544
region. Each of 100 timed iterations includes synchronous window acquisition,
GDI flush, diff, conversion to RGBA, JPEG quality 70 to a discard writer and
release. This directly exercises the native backend and processor, excluding
the stream timer and channel. There are two warm-up iterations per mode.

| Encoding strategy | FPS | p50 ms | p95 ms |
|---|---:|---:|---:|
| Changed area | 73.79 | 13.417 | 14.848 |
| Whole frame | 25.52 | 38.877 | 41.414 |

These results apply to the generated fixture and this run. A separate
unrestricted development run produced 46.70 and 22.04 FPS respectively.
A 25 FPS full-frame budget is 40 ms. The full-frame p95 exceeded that
budget even in the four-CPU run. Applications needing consistent throughput
should measure their actual renderer, image content and encoder.

A separate idle test exercised the asynchronous stream with a solid-color
1920×1080 test window and a 16 ms minimum interval. Over 5 seconds it made
23 further polls, delivered only the initial frame and dropped zero frames.
Two runs returned 0.00% and 1.25% of a logical processor via GetProcessTimes.
CPU accounting is quantized. A zero reading does not imply zero work.

```powershell
$env:CGO_ENABLED = "0"
$env:GOMAXPROCS = "4"
$env:SCREENFORGE_THROUGHPUT = "1"
go test -count=1 -v -run '^TestWindow(Idle|Throughput)$' .
```

## Portable processing and JPEG

`screenbench` runs the public Processor, Region and JPEG interfaces on
deterministic RGBA images. Each iteration first copies the changed rectangle
from one of two precomputed patterns. Static skips the copy, small updates
a 64×64 aligned patch, quarter updates the top left quadrant and full
repaints every pixel. Static is an unpaced comparison loop. In a capture
stream, idle backoff reduces the polling rate.

Three warm-up attempts precede timing. The table uses 100 attempts per
changing scenario and 2,000 for static to reduce CPU counter quantization.
Times are nearest-rank percentiles per attempted update, including skipped
frames. JPEG covers dirty rectangles at q70. CPU is process time divided by
elapsed time, with 100% representing one logical CPU. Short runs are sensitive
to timer granularity and other runtime activity. RSS is the final process
working set including the three source buffers, runtime and pools. It is
neither a peak memory measurement nor a cap. All changed attempts delivered
a frame. Allocations per attempt therefore equal allocations per delivered
frame on those rows. No JPEG is emitted for unchanged attempts.

| Size | Scenario | Attempts/s | Delivered FPS | p50 ms | p95 ms | CPU % | Allocs/attempt | RSS MiB | JPEG B/delivered |
|:-----|:---------|-----------:|--------------:|-------:|-------:|------:|---------------:|--------:|-----------------:|
| 1366x768 | static | 13485.0 | 0.0 | 0.069 | 0.095 | 94.8 | 0.000 | 27.0 | — |
| 1366x768 | small | 1770.7 | 1770.7 | 0.558 | 0.627 | 110.7 | 5.000 | 27.2 | 1398 |
| 1366x768 | quarter | 180.7 | 180.7 | 5.513 | 6.828 | 98.8 | 5.000 | 27.3 | 59547 |
| 1366x768 | full | 52.0 | 52.0 | 19.283 | 20.870 | 99.9 | 5.000 | 27.3 | 246090 |
| 1920x1080 | static | 4490.7 | 0.0 | 0.189 | 0.391 | 101.7 | 0.000 | 46.6 | — |
| 1920x1080 | small | 916.2 | 916.2 | 1.069 | 1.241 | 100.2 | 5.040 | 46.8 | 1567 |
| 1920x1080 | quarter | 95.8 | 95.8 | 10.424 | 11.109 | 100.3 | 5.000 | 46.9 | 122258 |
| 1920x1080 | full | 26.7 | 26.7 | 37.707 | 39.966 | 100.1 | 5.050 | 46.9 | 494639 |
| 2560x1440 | static | 1686.7 | 0.0 | 0.521 | 1.020 | 97.5 | 0.000 | 77.5 | — |
| 2560x1440 | small | 451.6 | 451.6 | 2.145 | 2.593 | 98.8 | 5.000 | 77.8 | 1412 |
| 2560x1440 | quarter | 53.4 | 53.4 | 18.733 | 20.107 | 100.1 | 5.000 | 77.8 | 214460 |
| 2560x1440 | full | 13.9 | 13.9 | 69.570 | 86.998 | 97.7 | 5.000 | 77.8 | 872647 |

At 1920×1080 with a quarter changing, forcing **full JPEG** in this synthetic
test yielded 26.2 FPS, p50 37.694 ms, p95 41.535 ms, CPU 100.0%, 5.000
allocations per frame, 46.5 MiB RSS and 470,111 bytes per delivered frame.
The default dirty-region path used 122,258 bytes. Payload measurements exclude
framing and rectangle metadata. Screen content and quantization change the ratio.

```powershell
go run ./cmd/screenbench -quality 70 -n 100
go run ./cmd/screenbench -quality 70 -scenario static -n 2000
go run ./cmd/screenbench -size 1920x1080 -scenario quarter -full-jpeg -n 100
go test -run '^$' -bench 'BenchmarkProcessor1080|BenchmarkDirtyRects1080|BenchmarkJPEG1080p' -benchtime=500ms -benchmem .
```

To match the host scheduling limits, run the commands from a shell whose
affinity is restricted to four logical processors. `GOMAXPROCS` alone limits
parallel Go execution. The benchmark uses QueryPerformanceCounter on Windows.
CPU and RSS are reported as unavailable on other platforms.

### Warm microbenchmarks

| 1080p operation | Time per operation | Heap bytes | Allocations |
|---|---:|---:|---:|
| Processor, static | 0.174 ms | 0 | 0 |
| Processor, one pixel changed | 0.679 ms | 0 | 0 |
| Dirty detection alone, static | 0.177 ms | 0 | 0 |
| Dirty detection alone, small change | 0.270 ms | 0 | 0 |
| JPEG, RGBA input | 19.402 ms | 384 | 5 |
| JPEG, BGRA input | 20.517 ms | 384 | 5 |

The JPEG microbenchmark uses its own pattern. Throughput figures across
different patterns are not interchangeable. Output size, tile fragmentation,
scaling and the number of frames held by consumers affect CPU and memory.

## Lifecycle checks

```powershell
$env:SCREENFORGE_INTEGRATION = "1"
go test -count=1 -cover ./...
go vet ./...
$env:SCREENFORGE_STRESS = "2m"
go test -run '^TestWindowStress$' -v -count=1 -timeout 175s .
```

The stress test resizes a real HWND between 433×247, 640×360, 801×451
and 320×192. The driver and fixture keep GUI work on dedicated threads.
Samples include all process handles, GDI and USER counts, and live Go heap
after GC. Resource checks compare the same window dimensions after warm-up.

The release run completed **7,308 resizes in 120 seconds** with
`GOMAXPROCS=4`. GDI stayed at 2 and USER at 5. Process handles went
from 176 to 182 and were at 182 for every ten-second sample. Post-GC
heap grew from 700,232 to 725,008 bytes. The earlier two-minute run
completed 7,268 resizes with 182 handles at both ends. The release
run passed the growth limits. These are process-wide snapshots.

The initial development stress runs exposed a resize between bounds lookup
and painting, and GUI state retained on reused threads. The release checks
geometry again after painting and retires each native capture thread.
Window tests use a pinned driver so unrelated scheduler threads do not
acquire GUI state while resizing the fixture.

Five race-instrumented batches of 100 warm-up plus 100 measured complete
Start/Close cycles each finished with zero GDI objects, 4 USER objects and
175 process handles in that run. Repeated tests also checked forced frames,
slow readers, concurrent cancellation, terminal errors, private desktop
rendering, two-display geometry and teardown. A finite run cannot establish
that every driver or long-lived workload is leak-free.

The opt-in live display pixel test was left off. Integration tests used
application-owned images. The observed primary bounds were (0,0)–(2560,1440)
and the secondary bounds were (−1920,127)–(0,1207). The private desktop
canvas covered (−1920,0)–(2560,1440). Native builds also compiled for
Windows/386 and Windows/arm64. The portable packages cross-compiled for
Linux/amd64 and macOS/arm64. Those cross-builds were not executed.
