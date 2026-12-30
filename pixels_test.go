package screenforge

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"math"
	"math/rand"
	"slices"
	"testing"
)

func TestPixelLayout(t *testing.T) {
	if !validLayout(3, 2, 20, 32) || !validLayout(1, 1, math.MaxInt, 4) {
		t.Fatal("padding is optional after the last row")
	}
	for _, tc := range [][4]int{
		{0, 1, 4, 4}, {1, -1, 4, 4}, {1, 1, 0, 4},
		{3, 2, 11, 40}, {3, 2, 20, 31}, {math.MaxInt, 1, math.MaxInt, 8},
		{1, math.MaxInt, 12, 16}, {1, 2, math.MaxInt, math.MaxInt},
	} {
		if validLayout(tc[0], tc[1], tc[2], tc[3]) {
			t.Errorf("accepted invalid layout %v", tc)
		}
	}
}

func TestBlackIgnoresAlphaAndPadding(t *testing.T) {
	p := make([]byte, 29)
	for _, i := range []int{3, 7, 11, 12, 13, 14, 15, 16, 20, 24, 28} {
		p[i] = 123
	}
	if !isBlack(p, 3, 2, 17) || isBlack(p[:28], 3, 2, 17) {
		t.Fatal("black frame with padded rows misclassified")
	}
	for _, i := range []int{0, 5, 10, 17, 22, 27} {
		p[i] = 1
		if isBlack(p, 3, 2, 17) {
			t.Errorf("missed non-black component at byte %d", i)
		}
		p[i] = 0
	}
}

func TestDirtyRectsMerging(t *testing.T) {
	const w, h, stride = 9, 7, 40
	cur, prev := make([]byte, (h-1)*stride+w*4), make([]byte, (h-1)*stride+w*4)
	for _, p := range []image.Point{
		{X: 1, Y: 1}, {X: 2, Y: 0}, {X: 8, Y: 1},
		{X: 0, Y: 2}, {X: 3, Y: 3}, {X: 8, Y: 3},
		{X: 0, Y: 4}, {X: 8, Y: 6},
	} {
		cur[p.Y*stride+p.X*4+1] = 1
	}
	prev[36] = 1 // padding
	want := []image.Rectangle{
		image.Rect(0, 0, 4, 4), image.Rect(8, 0, 9, 4),
		image.Rect(0, 4, 2, 6), image.Rect(8, 6, 9, 7),
	}
	got := dirtyRects(nil, cur, prev, w, h, stride, 2)
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for _, cell := range []int{9, math.MaxInt} {
		got = dirtyRects(got, cur, prev, w, h, stride, cell)
		if len(got) != 1 || got[0] != image.Rect(0, 0, w, h) {
			t.Fatalf("cell %d: %v", cell, got)
		}
	}
	clear(cur)
	if got = dirtyRects(got, cur, prev, w, h, stride, 2); len(got) != 0 {
		t.Fatalf("padding marked dirty: %v", got)
	}
}

func TestDirtyRectsCoverage(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	var scratch []image.Rectangle
	for n := 0; n < 150; n++ {
		w, h, cell := rng.Intn(80)+1, rng.Intn(50)+1, rng.Intn(17)+1
		if n == 0 {
			w, h, cell = 1100, 8, 1
		}
		stride := 4*w + rng.Intn(8)
		cur := make([]byte, (h-1)*stride+w*4)
		prev := make([]byte, len(cur))
		want := map[image.Point]bool{}
		for k := 0; k < w*h/20; k++ {
			x, y := rng.Intn(w), rng.Intn(h)
			cur[y*stride+4*x+rng.Intn(4)] = 1
			want[image.Pt(x/cell, y/cell)] = true
		}
		scratch = dirtyRects(scratch, cur, prev, w, h, stride, cell)
		for _, r := range scratch {
			if r.Empty() || !r.In(image.Rect(0, 0, w, h)) || r.Min.X%cell != 0 || r.Min.Y%cell != 0 ||
				(r.Max.X != w && r.Max.X%cell != 0) || (r.Max.Y != h && r.Max.Y%cell != 0) {
				t.Fatalf("case %d: invalid rectangle %v", n, r)
			}
			for y := r.Min.Y; y < r.Max.Y; y += cell {
				for x := r.Min.X; x < r.Max.X; x += cell {
					tile := image.Pt(x/cell, y/cell)
					if !want[tile] {
						t.Fatalf("case %d: duplicate or clean cell %v", n, tile)
					}
					delete(want, tile)
				}
			}
		}
		if len(want) != 0 {
			t.Fatalf("case %d: missed %d tiles", n, len(want))
		}
	}
}

func TestCompositeMatchesDrawOver(t *testing.T) {
	rng := rand.New(rand.NewSource(17))
	randomize := func(img *image.RGBA) {
		for y := img.Rect.Min.Y; y < img.Rect.Max.Y; y++ {
			for x := img.Rect.Min.X; x < img.Rect.Max.X; x++ {
				img.Set(x, y, color.NRGBA{R: byte(rng.Uint32()), G: byte(rng.Uint32()), B: byte(rng.Uint32()), A: byte(rng.Uint32())})
			}
		}
	}
	patch := image.NewRGBA(image.Rect(-5, -5, 20, 18)).SubImage(image.Rect(-3, 1, 16, 14)).(*image.RGBA)
	randomize(patch)
	saved := bytes.Clone(patch.Pix)
	for _, format := range []PixelFormat{RGBA, BGRA} {
		for _, at := range []image.Point{image.Pt(-5, -3), image.Pt(4, 5)} {
			bounds := image.Rect(0, 0, 17, 13)
			ref := &image.RGBA{Rect: bounds, Stride: 77, Pix: bytes.Repeat([]byte{202}, 77*12+4*17)}
			randomize(ref)
			f := Frame{Width: 17, Height: 13, Stride: 77, Format: format, Pixels: bytes.Clone(ref.Pix), Rect: bounds.Add(image.Pt(-400, 20)), Valid: true}
			swap := func() {
				if format == BGRA {
					for y := 0; y < f.Height; y++ {
						for x := 0; x < f.Width; x++ {
							i := y*f.Stride + x*4
							f.Pixels[i], f.Pixels[i+2] = f.Pixels[i+2], f.Pixels[i]
						}
					}
				}
			}
			swap()
			if err := Composite(&f, patch, at); err != nil {
				t.Fatal(err)
			}
			swap()
			r := image.Rectangle{Min: at, Max: at.Add(patch.Rect.Size())}
			draw.Draw(ref, r, patch, patch.Rect.Min, draw.Over)
			if !bytes.Equal(ref.Pix, f.Pixels) || !bytes.Equal(saved, patch.Pix) {
				t.Fatalf("format %d, at %v: unexpected pixels or patch mutation", format, at)
			}
			if !f.Valid || f.Black || !slices.Equal(f.Dirty, []image.Rectangle{r.Intersect(bounds)}) {
				t.Fatalf("incorrect flags or dirty bounds %v", f.Dirty)
			}
		}
	}
}

func TestCompositeEdges(t *testing.T) {
	f := Frame{Width: 1, Height: 1, Stride: 4, Format: RGBA, Black: true, Pixels: []byte{0, 0, 0, 255}}
	patch := image.NewRGBA(image.Rect(0, 0, 2, 1))
	patch.SetRGBA(1, 0, color.RGBA{R: 255, A: 255})
	for _, p := range []image.Point{image.Pt(math.MinInt, 0), image.Pt(math.MaxInt, 0), {}} {
		if err := Composite(&f, patch, p); err != nil || len(f.Dirty) != 0 || !f.Black {
			t.Fatal("outside or transparent patch changed frame")
		}
	}
	f.Keyframe = true
	if err := Composite(&f, patch, image.Pt(-1, 0)); err != nil || len(f.Dirty) != 0 || f.Black || f.Valid {
		t.Fatal("keyframe flags are inconsistent")
	}
	f.Keyframe = false
	patch.SetRGBA(0, 0, color.RGBA{A: 255})
	if err := Composite(&f, patch, image.Point{}); err != nil || !f.Black || len(f.Dirty) != 1 {
		t.Fatal("opaque black patch misclassified")
	}
	if Composite(nil, patch, image.Point{}) == nil || Composite(&f, nil, image.Point{}) == nil {
		t.Fatal("nil argument accepted")
	}
	patch.Pix = patch.Pix[:4]
	if Composite(&f, patch, image.Point{}) == nil {
		t.Fatal("short patch accepted")
	}
}

func BenchmarkDirtyRects1080(b *testing.B) {
	const w, h = 1920, 1080
	for _, mode := range []string{"static", "small", "full"} {
		b.Run(mode, func(b *testing.B) {
			prev, cur := make([]byte, w*h*4), make([]byte, w*h*4)
			switch mode {
			case "small":
				cur[(w*h/2)*4] = 1
			case "full":
				for i := range cur {
					cur[i] = 1
				}
			}
			scratch := make([]image.Rectangle, 0, 4)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				scratch = dirtyRects(scratch, cur, prev, w, h, w*4, 16)
			}
		})
	}
}
