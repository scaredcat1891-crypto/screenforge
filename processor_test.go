package screenforge

import (
	"bytes"
	"image"
	"math/rand"
	"testing"
)

func processorSurface(w, h, padding int) Surface {
	stride := w*4 + padding
	p := bytes.Repeat([]byte{0xab}, stride*h-padding)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			i := y*stride + x*4
			p[i], p[i+1], p[i+2], p[i+3] = byte(x), byte(y), 80, 120
		}
	}
	return Surface{
		Rect:   image.Rect(-70, -10, w-70, h-10),
		Pixels: p, Stride: stride, Format: BGRA,
	}
}

func TestProcessorHistory(t *testing.T) {
	p, err := NewProcessor(Config{PixelFormat: RGBA, DirtyCell: 16})
	if err != nil {
		t.Fatal(err)
	}
	s := processorSurface(35, 21, 7)
	requireFrame := func() Frame {
		t.Helper()
		f, changed, err := p.Process(s)
		if err != nil || !changed {
			t.Fatalf("expected a frame, changed=%v err=%v", changed, err)
		}
		return f
	}
	f := requireFrame()
	if !f.Keyframe || !f.Valid || f.Black || f.Format != RGBA || f.Rect != s.Rect ||
		f.Width != 35 || f.Height != 21 || f.Stride < 35*4 {
		t.Fatalf("unexpected first frame: rect=%v stride=%d key=%v valid=%v black=%v",
			f.Rect, f.Stride, f.Keyframe, f.Valid, f.Black)
	}
	seq, gen := f.Seq, f.Generation
	last := 20*f.Stride + 34*4
	if got := f.Pixels[last : last+4]; !bytes.Equal(got, []byte{80, 20, 34, 120}) {
		t.Fatalf("wrong RGBA pixel in last row: %v", got)
	}
	// A consumer can composite into its frame without changing the source
	// or the reference image used for subsequent comparisons.
	f.Pixels[0] = 0xff
	if s.Pixels[2] != 80 {
		t.Fatal("returned frame aliases caller's surface")
	}
	f.Release()
	f.Release()
	s.Pixels[35*4]++ // only padding changed
	if same, changed, err := p.Process(s); err != nil || changed {
		same.Release()
		t.Fatalf("unchanged pixels were not skipped: changed=%v err=%v", changed, err)
	}

	p.RequestFull()
	forced := requireFrame()
	if !forced.Keyframe || forced.Seq <= seq || forced.Generation != gen || forced.Pixels[0] != 80 {
		t.Fatal("requested keyframe did not reproduce unmodified source")
	}
	defer forced.Release()

	s.Pixels[20*s.Stride+34*4+3]++ // alpha-only change in the clipped corner tile
	delta := requireFrame()
	if delta.Keyframe || delta.Generation != gen || delta.Seq <= forced.Seq ||
		len(delta.Dirty) != 1 || delta.Dirty[0] != image.Rect(32, 16, 35, 21) {
		t.Fatalf("unexpected corner delta: key=%v dirty=%v", delta.Keyframe, delta.Dirty)
	}
	if forced.Pixels[last+3] != 120 || delta.Pixels[20*delta.Stride+34*4+3] != 121 {
		t.Fatal("new capture modified a retained frame or lost alpha")
	}
	delta.Release()

	s.Rect = s.Rect.Add(image.Pt(-150, 21))
	moved := requireFrame()
	if !moved.Keyframe || moved.Generation == gen || moved.Rect != s.Rect {
		t.Fatal("a moved surface must begin a new generation")
	}
	gen = moved.Generation
	moved.Release()

	s = processorSurface(36, 22, 0)
	resized := requireFrame()
	defer resized.Release()
	if !resized.Keyframe || resized.Generation == gen || resized.Rect != s.Rect {
		t.Fatal("a resized surface must begin a new generation")
	}
}

func TestProcessorStaleRelease(t *testing.T) {
	p, err := NewProcessor(Config{PixelFormat: BGRA})
	if err != nil {
		t.Fatal(err)
	}
	s := processorSurface(16, 16, 0)
	for i := 0; i < 32; i++ {
		s.Pixels[0] = byte(i * 3)
		p.RequestFull()
		one, ok, err := p.Process(s)
		if err != nil || !ok {
			t.Fatalf("first capture failed: ok=%v err=%v", ok, err)
		}
		stale := one
		one.Release()
		s.Pixels[0]++
		two, ok, err := p.Process(s)
		if err != nil || !ok {
			t.Fatalf("second capture failed: ok=%v err=%v", ok, err)
		}
		// If the slot was reused, the old copy must not release its new lease.
		stale.Release()
		s.Pixels[0]++
		three, ok, err := p.Process(s)
		if err != nil || !ok {
			t.Fatalf("third capture failed: ok=%v err=%v", ok, err)
		}
		if two.Pixels[0] != byte(i*3+1) || three.Pixels[0] != byte(i*3+2) ||
			&two.Pixels[0] == &three.Pixels[0] {
			t.Fatal("repeated release recycled a live buffer")
		}
		two.Release()
		three.Release()
	}
}

func TestProcessorFit(t *testing.T) {
	for _, tc := range []struct{ maxW, maxH, wantW, wantH int }{
		{0, 0, 13, 7}, {26, 14, 13, 7}, {8, 0, 8, 4}, {0, 4, 7, 4},
		{8, 5, 8, 4}, {8, 4, 7, 4}, {1, 1, 1, 1},
	} {
		p, err := NewProcessor(Config{PixelFormat: RGBA, MaxWidth: tc.maxW, MaxHeight: tc.maxH})
		if err != nil {
			t.Fatal(err)
		}
		s := processorSurface(13, 7, 3)
		f, changed, err := p.Process(s)
		if err != nil || !changed {
			t.Fatalf("limits %+v: changed=%v err=%v", tc, changed, err)
		}
		if f.Width != tc.wantW || f.Height != tc.wantH || f.Rect.Size() != image.Pt(tc.wantW, tc.wantH) {
			t.Fatalf("limits %+v: got %dx%d rect=%v", tc, f.Width, f.Height, f.Rect)
		}
		for y := 0; y < f.Height; y++ {
			for x := 0; x < f.Width; x++ {
				i := y*f.Stride + x*4
				if f.Pixels[i] != 80 || f.Pixels[i+3] != 120 {
					t.Fatalf("incorrect scaled RGBA or padding leaked into pixel at %d,%d", x, y)
				}
			}
		}
		f.Release()
	}
}

func TestProcessorInvalidGeometry(t *testing.T) {
	p, err := NewProcessor(Config{PixelFormat: RGBA})
	if err != nil {
		t.Fatal(err)
	}
	maxInt := int(^uint(0) >> 1)
	pix := make([]byte, 16)
	rect := image.Rect(0, 0, 2, 2)
	for i, s := range []Surface{
		{},
		{Rect: image.Rectangle{Min: image.Pt(2, 0), Max: image.Pt(0, 2)}, Pixels: pix, Stride: 8},
		{Rect: rect, Pixels: pix, Stride: 7},
		{Rect: rect, Pixels: pix, Stride: -8},
		{Rect: rect, Pixels: pix[:15], Stride: 8},
		{Rect: rect, Pixels: pix, Stride: 8, Format: PixelFormat(254)},
		{Rect: rect, Pixels: pix, Stride: maxInt},
		{Rect: image.Rect(0, 0, maxInt, 1), Pixels: pix, Stride: 8},
		{Rect: image.Rect(-maxInt, 0, maxInt, 1), Pixels: pix, Stride: 8},
	} {
		if f, changed, err := p.Process(s); err == nil || changed {
			f.Release()
			t.Errorf("case %d: changed=%v err=%v", i, changed, err)
		}
	}
	s := processorSurface(2, 2, 0)
	clear(s.Pixels)
	s.Pixels[3], s.Pixels[7], s.Pixels[11], s.Pixels[15] = 255, 255, 255, 255
	f, changed, err := p.Process(s)
	if err != nil || !changed || !f.Keyframe || !f.Black {
		t.Fatalf("expected a black keyframe after bad inputs: changed=%v black=%v err=%v", changed, f.Black, err)
	}
	f.Release()
}

// Rebuild a packed BGRA image solely from each emitted delta. At every step
// it must equal the source, including after several coalesced edits.
func TestProcessorDeltaReconstruction(t *testing.T) {
	p, err := NewProcessor(Config{PixelFormat: BGRA, DirtyCell: 8})
	if err != nil {
		t.Fatal(err)
	}
	const w, h = 63, 35
	s := processorSurface(w, h, 5)
	reconstructed := make([]byte, w*h*4)
	bounds := image.Rect(0, 0, w, h)
	rng := rand.New(rand.NewSource(42))
	for step := 0; step < 100; step++ {
		for i := rng.Intn(10); i > 0; i-- {
			s.Pixels[rng.Intn(h)*s.Stride+rng.Intn(w*4)]++
		}
		if step%29 == 0 {
			p.RequestFull()
		}
		f, changed, err := p.Process(s)
		if err != nil {
			t.Fatal(err)
		}
		if changed {
			rects := f.Dirty
			if f.Keyframe {
				rects = []image.Rectangle{bounds}
			}
			for _, r := range rects {
				if r.Empty() || !r.In(bounds) {
					t.Fatalf("step %d: invalid dirty rectangle %v", step, r)
				}
				for y := r.Min.Y; y < r.Max.Y; y++ {
					dst := (y*w + r.Min.X) * 4
					src := y*f.Stride + r.Min.X*4
					copy(reconstructed[dst:], f.Pixels[src:src+r.Dx()*4])
				}
			}
			f.Release()
		}
		for y := 0; y < h; y++ {
			if !bytes.Equal(reconstructed[y*w*4:][:w*4], s.Pixels[y*s.Stride:][:w*4]) {
				t.Fatalf("step %d: deltas failed to reconstruct row %d", step, y)
			}
		}
	}
}
