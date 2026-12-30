package main

import (
	"bytes"
	"image"
	"image/jpeg"
	"testing"

	sf "github.com/scaredcat1891-crypto/screenforge"
)

func TestRedraw(t *testing.T) {
	size := image.Pt(1366, 768)
	areas := map[string]int{"static": 0, "small": 64 * 64, "quarter": 683 * 384, "full": 1366 * 768}
	for _, scenario := range scenarios {
		t.Run(scenario, func(t *testing.T) {
			s := newScene(size, scenario)
			s.redraw(1)
			changed := 0
			for y := 0; y < size.Y; y++ {
				for x := 0; x < size.X; x++ {
					i := y*s.surface.Stride + 4*x
					if s.surface.Pixels[i+3] != 255 {
						t.Fatalf("invalid alpha at (%d,%d)", x, y)
					}
					if s.surface.Pixels[i] != s.images[0][i] {
						changed++
					}
				}
			}
			if changed != areas[scenario] {
				t.Fatalf("changed pixels %d, want %d", changed, areas[scenario])
			}
			s.redraw(2)
			if !bytes.Equal(s.surface.Pixels, s.images[0]) {
				t.Fatal("did not return to first image")
			}
		})
	}
}

func TestEncodeArea(t *testing.T) {
	s := newScene(image.Pt(128, 96), "small")
	f := sf.Frame{Width: 128, Height: 96, Stride: s.surface.Stride, Rect: s.surface.Rect,
		Format: sf.RGBA, Pixels: s.surface.Pixels, Dirty: []image.Rectangle{s.dirty}, Valid: true}
	for _, tc := range []struct {
		force, key bool
		size       image.Point
	}{
		{false, false, s.dirty.Size()},
		{true, false, s.surface.Rect.Size()},
		{false, true, s.surface.Rect.Size()},
	} {
		f.Keyframe = tc.key
		var b bytes.Buffer
		if err := encodeFrame(&b, sf.JPEG{Quality: 70}, &f, tc.force); err != nil {
			t.Fatal(err)
		}
		config, err := jpeg.DecodeConfig(&b)
		if err != nil {
			t.Fatal(err)
		}
		if got := image.Pt(config.Width, config.Height); got != tc.size {
			t.Errorf("JPEG size %v, want %v", got, tc.size)
		}
	}
}

func TestMeasure(t *testing.T) {
	for _, name := range scenarios {
		t.Run(name, func(t *testing.T) {
			o := options{n: 3, quality: 70}
			r, err := measure(o, image.Pt(128, 96), name)
			if err != nil {
				t.Fatal(err)
			}
			if r.p50 > r.p95 || r.p95 > r.elapsed {
				t.Errorf("invalid percentiles in %+v", r)
			}
			if name == "static" {
				if r.delivered != 0 || r.bytes != 0 {
					t.Errorf("static result %+v", r)
				}
			} else if r.delivered != o.n || r.bytes == 0 {
				t.Errorf("dynamic result %+v", r)
			}
		})
	}
}

func TestOptions(t *testing.T) {
	o := options{n: 1, quality: 70, size: "1920x1080", scenario: "quarter"}
	if err := o.validate(); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*options){
		func(o *options) { o.n = 0 },
		func(o *options) { o.quality = 101 },
		func(o *options) { o.size = "unknown" },
		func(o *options) { o.scenario = "unknown" },
	} {
		invalid := o
		change(&invalid)
		if invalid.validate() == nil {
			t.Errorf("accepted %+v", invalid)
		}
	}
}
