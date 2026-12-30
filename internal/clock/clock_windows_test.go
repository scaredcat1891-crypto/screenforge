package clock

import (
	"testing"
	"time"
)

func TestClockSamples(t *testing.T) {
	clock, err := New()
	if err != nil {
		t.Fatal(err)
	}
	start := clock.Now()
	count := testing.AllocsPerRun(1000, func() {
		if d := clock.Since(clock.Now()); d < 0 {
			t.Fatalf("invalid sample interval %v", d)
		}
	})
	if count != 0 {
		t.Fatalf("clock allocated %.1f objects per sample", count)
	}
	time.Sleep(10 * time.Millisecond)
	if d := clock.Since(start); d < 5*time.Millisecond {
		t.Fatalf("unexpected elapsed time %v", d)
	}
}
