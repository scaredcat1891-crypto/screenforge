package screenforge

import (
	"context"
	"errors"
	"image"
	"testing"
	"time"
)

func TestFragmentedFramePromoted(t *testing.T) {
	p, _ := NewProcessor(Config{DirtyCell: 1})
	s := Surface{Rect: image.Rect(0, 0, 320, 192), Pixels: make([]byte, 320*192*4), Stride: 320 * 4}
	f, _, _ := p.Process(s)
	f.Release()
	for y := 0; y < 192; y++ {
		for x := y % 2; x < 320; x += 2 {
			s.Pixels[y*s.Stride+x*4] = 23
		}
	}
	f, ok, err := p.Process(s)
	defer f.Release()
	if err != nil || !ok || !f.Keyframe || len(f.Dirty) != 0 || cap(p.dirty) > maxDirty*2 {
		t.Fatalf("fragmented frame not bounded, err %v, capacity %d", err, cap(p.dirty))
	}
}

func TestReservedByte(t *testing.T) {
	p, _ := NewProcessor(Config{})
	s := Surface{Rect: image.Rect(0, 0, 7, 9), Pixels: make([]byte, 7*9*4), Stride: 28}
	f, _, _ := p.process(s, time.Now(), true)
	if !f.Black || f.Pixels[3] != 255 {
		t.Fatal("uninitialized DIB alpha")
	}
	f.Release()
	for i := 3; i < len(s.Pixels); i += 4 {
		s.Pixels[i] = byte(i)
	}
	if _, ok, err := p.process(s, time.Now(), true); ok || err != nil {
		t.Fatalf("alpha caused a delta: %v", err)
	}
	s.Pixels[len(s.Pixels)-2] = 1
	f, ok, err := p.process(s, time.Now(), true)
	defer f.Release()
	if err != nil || !ok || f.Black {
		t.Fatalf("last RGB change lost: %v", err)
	}
}

func TestBadSettings(t *testing.T) {
	for _, cfg := range []Config{
		{Target: Target{Kind: KWindow}}, {Target: Target{Kind: Kind(15)}}, {Target: Target{Index: -2}}, {Target: Target{Kind: KDesktop, Desktop: "wrong\\name"}}, {Target: Target{Kind: KDesktop}}, {Target: Target{Index: 1, HWND: 1}}, {MinInterval: -1}, {DirtyCell: -1}, {MaxWidth: -1}, {MaxHeight: -1}, {PixelFormat: 2},
	} {
		c, _ := testStream(t)
		if _, err := c.Start(context.Background(), cfg); !errors.Is(err, ErrInvalidConfig) {
			t.Fatalf("accepted %+v: %v", cfg, err)
		}
	}
	if _, _, err := new(Processor).Process(Surface{}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatal(err)
	}
}

func BenchmarkProcessor1080(b *testing.B) {
	for _, change := range []bool{false, true} {
		name := "static"
		if change {
			name = "small"
		}
		b.Run(name, func(b *testing.B) {
			p, _ := NewProcessor(Config{})
			s := Surface{Rect: image.Rect(0, 0, 1920, 1080), Pixels: make([]byte, 1920*1080*4), Stride: 1920 * 4}
			s.Pixels[0] = 1
			for i := 0; i < 3; i++ {
				s.Pixels[4]++
				f, _, _ := p.Process(s)
				f.Release()
			}
			b.ReportAllocs()
			for b.Loop() {
				if change {
					s.Pixels[4]++
				}
				f, ok, err := p.Process(s)
				if err != nil || ok != change {
					b.Fatal("unexpected processing result")
				}
				f.Release()
			}
		})
	}
}
