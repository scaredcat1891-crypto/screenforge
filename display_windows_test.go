package screenforge

import (
	"os"
	"testing"
	"time"
)

// Explicit opt-in because this test reads the real input desktop. Do not
// serialize, log or persist the image. No external process is started.
func TestDisplayReadback(t *testing.T) {
	if os.Getenv("SCREENFORGE_DISPLAY_TEST") != "1" {
		t.Skip("requires explicit access to the live display")
	}
	targets := []Target{{Kind: KMonitor, Index: AllMonitors}}
	for i := 0; i < metric(80); i++ {
		targets = append(targets, Target{Kind: KMonitor, Index: i})
	}
	for _, target := range targets {
		c, err := New()
		if err != nil {
			t.Fatal(err)
		}
		ch, err := c.Start(t.Context(), Config{Target: target, PixelFormat: BGRA, MinInterval: time.Hour})
		if err != nil {
			c.Close()
			t.Fatal(err)
		}
		select {
		case f, ok := <-ch:
			if !ok || !f.Valid || !f.Keyframe || !encodable(&f) || f.Stride != 4*f.Rect.Dx() {
				t.Errorf("display %d: invalid first frame, err=%v", target.Index, c.Err())
			}
			f.Release()
		case <-time.After(5 * time.Second):
			t.Error("no display frame")
		}
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
