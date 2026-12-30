// Command screenbench measures a deterministic image processing workload.
//
// No display or capture device is accessed. Each timed iteration copies a
// changed rectangle from one of two pregenerated images, calls Process,
// encodes any delivered image (or each dirty rectangle), and releases it.
package main

import (
	"errors"
	"flag"
	"fmt"
	"image"
	"io"
	"os"
	"runtime"
	"slices"
	"time"

	sf "github.com/scaredcat1891-crypto/screenforge"
	"github.com/scaredcat1891-crypto/screenforge/internal/clock"
)

var sizes = []image.Point{{X: 1366, Y: 768}, {X: 1920, Y: 1080}, {X: 2560, Y: 1440}}
var scenarios = []string{"static", "small", "quarter", "full"}

type options struct {
	n, quality     int
	fullJPEG       bool
	size, scenario string
}

func (o options) validate() error {
	if o.n < 1 || o.n > 10_000_000 {
		return errors.New("-n must be between 1 and 10000000")
	}
	if o.quality < 1 || o.quality > 100 {
		return errors.New("-quality must be between 1 and 100")
	}
	if o.size != "all" && !slices.ContainsFunc(sizes, func(s image.Point) bool { return sizeName(s) == o.size }) {
		return errors.New("unknown -size, see -help")
	}
	if o.scenario != "all" && !slices.Contains(scenarios, o.scenario) {
		return errors.New("unknown -scenario, see -help")
	}
	return nil
}

func sizeName(s image.Point) string { return fmt.Sprintf("%dx%d", s.X, s.Y) }

func main() {
	var o options
	flag.IntVar(&o.n, "n", 100, "timed attempts per case, after warmup")
	flag.IntVar(&o.quality, "quality", 70, "JPEG quality (1–100)")
	flag.BoolVar(&o.fullJPEG, "full-jpeg", false, "encode each delivered frame in full instead of encoding dirty rectangles")
	flag.StringVar(&o.size, "size", "all", "all, 1366x768, 1920x1080 or 2560x1440")
	flag.StringVar(&o.scenario, "scenario", "all", "all, static, small (64x64), quarter or full")
	flag.Parse()
	if err := o.validate(); err != nil || flag.NArg() != 0 {
		if err == nil {
			err = errors.New("unexpected positional argument")
		}
		fmt.Fprintln(os.Stderr, "screenbench:", err)
		os.Exit(2)
	}
	if err := run(os.Stdout, o); err != nil {
		fmt.Fprintln(os.Stderr, "screenbench:", err)
		os.Exit(1)
	}
}

func run(w io.Writer, o options) error {
	mode := "dirty"
	if o.fullJPEG {
		mode = "full"
	}
	fmt.Fprintf(w, "Synthetic RGBA, 16 px cells, %s JPEG q%d, %d timed attempts per case, %s %s/%s, GOMAXPROCS=%d.\n\n",
		mode, o.quality, o.n, runtime.Version(), runtime.GOOS, runtime.GOARCH, runtime.GOMAXPROCS(0))
	fmt.Fprintln(w, "| Size | Scenario | Attempts/s | Delivered FPS | p50 ms | p95 ms | CPU % | Allocs/attempt | RSS MiB | JPEG B/delivered |")
	fmt.Fprintln(w, "|:-----|:---------|-----------:|--------------:|-------:|-------:|------:|---------------:|--------:|-----------------:|")
	for _, s := range sizes {
		if o.size != "all" && sizeName(s) != o.size {
			continue
		}
		for _, name := range scenarios {
			if o.scenario != "all" && name != o.scenario {
				continue
			}
			// Let the previous case's pools expire before constructing images.
			runtime.GC()
			runtime.GC()
			r, err := measure(o, s, name)
			if err != nil {
				return fmt.Errorf("%s %s: %w", sizeName(s), name, err)
			}
			cpu, rss, bytes := "n/a", "n/a", "—"
			if r.cpu >= 0 {
				cpu = fmt.Sprintf("%.1f", 100*float64(r.cpu)/float64(r.elapsed))
			}
			if r.rss != 0 {
				rss = fmt.Sprintf("%.1f", float64(r.rss)/(1<<20))
			}
			if r.delivered > 0 {
				bytes = fmt.Sprint(r.bytes / uint64(r.delivered))
			}
			_, err = fmt.Fprintf(w, "| %s | %s | %.1f | %.1f | %.3f | %.3f | %s | %.3f | %s | %s |\n",
				sizeName(s), name, float64(o.n)/r.elapsed.Seconds(), float64(r.delivered)/r.elapsed.Seconds(),
				r.p50.Seconds()*1e3, r.p95.Seconds()*1e3, cpu, float64(r.allocs)/float64(o.n), rss, bytes)
			if err != nil {
				return err
			}
		}
	}
	_, err := fmt.Fprintln(w, "\nLatency is per attempt, including skipped frames. CPU uses one core as 100%. RSS is the final working set including synthetic images. No OS capture or pacing.")
	return err
}

type result struct {
	elapsed, p50, p95, cpu time.Duration
	delivered              int
	bytes, allocs, rss     uint64
}

func measure(o options, size image.Point, scenario string) (result, error) {
	proc, err := sf.NewProcessor(sf.Config{PixelFormat: sf.RGBA, DirtyCell: 16})
	if err != nil {
		return result{}, err
	}
	src := newScene(size, scenario)
	enc := sf.JPEG{Quality: o.quality}
	var written byteCount
	attempt := func(i int) (bool, error) {
		src.redraw(i)
		f, ok, err := proc.Process(src.surface)
		if err != nil || !ok {
			return ok, err
		}
		err = encodeFrame(&written, enc, &f, o.fullJPEG)
		f.Release()
		return true, err
	}

	meterClock, err := clock.New()
	if err != nil {
		return result{}, err
	}
	times := make([]time.Duration, o.n)
	// Warm up the initial keyframe, a delta, and a return to the baseline.
	for i := 0; i <= 2; i++ {
		ok, err := attempt(i)
		if err != nil {
			return result{}, err
		}
		if ok != (i == 0 || scenario != "static") {
			return result{}, errors.New("unexpected warmup delivery")
		}
	}
	written = 0
	var before, after runtime.MemStats
	var meter processMeter
	var r result
	meter.cpuTime() // resolve lazy imports outside the allocation sample
	runtime.ReadMemStats(&before)
	cpu0 := meter.cpuTime()
	start := meterClock.Now()
	for i := range times {
		t := meterClock.Now()
		ok, err := attempt(i + 1)
		times[i] = meterClock.Since(t)
		if times[i] < 0 {
			return result{}, errors.New("invalid latency sample")
		}
		if err != nil {
			return result{}, err
		}
		if ok {
			r.delivered++
		}
	}
	r.elapsed = meterClock.Since(start)
	if r.elapsed <= 0 {
		return result{}, errors.New("invalid elapsed time")
	}
	cpu1 := meter.cpuTime()
	runtime.ReadMemStats(&after)
	r.rss = residentBytes()
	runtime.KeepAlive(src)
	runtime.KeepAlive(proc)
	if scenario == "static" && r.delivered != 0 || scenario != "static" && r.delivered != o.n {
		return result{}, fmt.Errorf("unexpected delivery count %d", r.delivered)
	}
	r.cpu = -1
	if cpu0 >= 0 && cpu1 >= cpu0 {
		r.cpu = cpu1 - cpu0
	}
	r.allocs = after.Mallocs - before.Mallocs
	r.bytes = uint64(written)
	slices.Sort(times)
	r.p50 = times[(len(times)*50-1)/100]
	r.p95 = times[(len(times)*95-1)/100]
	return r, nil
}

type byteCount uint64

func (b *byteCount) Write(p []byte) (int, error) {
	*b += byteCount(len(p))
	return len(p), nil
}

func encodeFrame(w io.Writer, enc sf.JPEG, f *sf.Frame, full bool) error {
	if full || f.Keyframe {
		return enc.Encode(w, f)
	}
	if len(f.Dirty) == 0 {
		return errors.New("delta has no dirty rectangles")
	}
	for _, r := range f.Dirty {
		view, err := f.Region(r)
		if err != nil {
			return err
		}
		if err = enc.Encode(w, &view); err != nil {
			return err
		}
	}
	return nil
}
