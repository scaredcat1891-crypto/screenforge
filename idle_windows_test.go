package screenforge

import (
	"os"
	"testing"
	"time"

	"github.com/scaredcat1891-crypto/screenforge/internal/clock"
	"golang.org/x/sys/windows"
)

func testCPUTime(t *testing.T) time.Duration {
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(windows.CurrentProcess(), &created, &exited, &kernel, &user); err != nil {
		t.Fatal(err)
	}
	ticks := func(x windows.Filetime) uint64 { return uint64(x.HighDateTime)<<32 | uint64(x.LowDateTime) }
	return time.Duration(ticks(kernel)+ticks(user)) * 100 * time.Nanosecond
}

func TestWindowIdle(t *testing.T) {
	if os.Getenv("SCREENFORGE_THROUGHPUT") != "1" {
		t.Skip("set SCREENFORGE_THROUGHPUT=1")
	}
	w := newTestWindow(t, 0, 1920, 1080)
	c, ch := fixtureCapture(t, w)
	fixtureKeyframe(t, c, ch, 1920, 1080)
	start := clock.Now()
	cpu := testCPUTime(t)
	select {
	case f, ok := <-ch:
		f.Release()
		t.Fatalf("static stream emitted or ended early: open=%v err=%v", ok, c.Err())
	case <-time.After(5 * time.Second):
	}
	cpu = testCPUTime(t) - cpu
	elapsed := clock.Since(start)
	stats := c.Stats()
	if stats.Captured <= 1 || stats.Changed != 1 || stats.Dropped != 0 {
		t.Fatal(stats)
	}
	t.Logf("1080p static HWND: %v, %d polls, %.2f%% of a logical CPU, one initial frame", elapsed, stats.Captured-1, 100*float64(cpu)/float64(elapsed))
}
