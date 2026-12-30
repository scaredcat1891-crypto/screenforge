package screenforge

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"sync"
	"testing"
	"time"
)

func jpegFixture(w, h, padding int, format PixelFormat) Frame {
	stride := w*4 + padding
	// A borrowed region need not have trailing padding on its last row.
	p := bytes.Repeat([]byte{0xcc}, stride*h-padding)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			i := y*stride + x*4
			p[i], p[i+1], p[i+2], p[i+3] = 224, 96, 45, 255
			if format == BGRA {
				p[i], p[i+2] = p[i+2], p[i]
			}
		}
	}
	return Frame{
		Width: w, Height: h, Stride: stride, Pixels: p, Format: format,
		Rect: image.Rect(-31, 4, w-31, h+4), Seq: 9, Generation: 3,
		Timestamp: time.Unix(100, 0), Valid: true,
	}
}

func TestJPEGPaddedFrame(t *testing.T) {
	var reference []byte
	for _, format := range []PixelFormat{RGBA, BGRA} {
		f := jpegFixture(37, 19, 7, format)
		original := bytes.Clone(f.Pixels)
		var out bytes.Buffer
		if err := f.Encode(&out, nil); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(f.Pixels, original) {
			t.Fatalf("format %v: pixels changed", format)
		}
		if reference == nil {
			reference = bytes.Clone(out.Bytes())
		} else if !bytes.Equal(reference, out.Bytes()) {
			t.Fatal("RGBA and BGRA encoded differently")
		}
		got, err := jpeg.Decode(&out)
		if err != nil {
			t.Fatal(err)
		}
		if got.Bounds() != image.Rect(0, 0, f.Width, f.Height) {
			t.Fatalf("unexpected JPEG bounds %v", got.Bounds())
		}
		for _, pt := range []image.Point{{}, {36, 18}, {10, 5}} {
			c := color.RGBAModel.Convert(got.At(pt.X, pt.Y)).(color.RGBA)
			if c.R < 220 || c.R > 228 || c.G < 92 || c.G > 100 || c.B < 41 || c.B > 49 {
				t.Fatalf("wrong color at %v: %v", pt, c)
			}
		}
	}
	f := jpegFixture(37, 19, 0, RGBA)
	for _, q := range []int{1, 75, 100} {
		var out bytes.Buffer
		if err := f.Encode(&out, JPEG{Quality: q}); err != nil {
			t.Fatal(err)
		}
		if bytes.Equal(reference, out.Bytes()) != (q == 75) {
			t.Fatalf("unexpected JPEG result for quality %d", q)
		}
	}
}

func TestRegionBorrowedFrame(t *testing.T) {
	f := jpegFixture(31, 25, 3, BGRA)
	r := image.Rect(7, 9, 31, 25)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		clear(f.Pixels[y*f.Stride+4*r.Min.X : y*f.Stride+4*r.Max.X])
	}
	v, err := f.Region(r)
	if err != nil {
		t.Fatal(err)
	}
	if v.Rect != r.Add(f.Rect.Min) || v.Width != r.Dx() || v.Height != r.Dy() ||
		v.Stride != f.Stride || v.Format != f.Format || !v.Keyframe || !v.Black ||
		v.Valid != f.Valid || v.Seq != f.Seq || v.Generation != f.Generation || v.Timestamp != f.Timestamp {
		t.Fatal("unexpected region metadata")
	}
	at := r.Min.Y*f.Stride + r.Min.X*4
	if &v.Pixels[0] != &f.Pixels[at] || len(v.Pixels) != len(f.Pixels)-at || cap(v.Pixels) != len(v.Pixels) {
		t.Fatal("region does not borrow the expected portion of the source")
	}
	var out bytes.Buffer
	if err := v.Encode(&out, JPEG{Quality: 70}); err != nil {
		t.Fatal(err)
	}
	got, err := jpeg.Decode(&out)
	if err != nil {
		t.Fatal(err)
	}
	if got.Bounds().Size() != r.Size() {
		t.Fatalf("unexpected crop dimensions %v", got.Bounds())
	}
	for y := 0; y < r.Dy(); y++ {
		for x := 0; x < r.Dx(); x++ {
			red, green, blue, _ := got.At(x, y).RGBA()
			if red|green|blue > 3*257 {
				t.Fatalf("region included surrounding pixels at (%d,%d)", x, y)
			}
		}
	}
	for _, bad := range []image.Rectangle{{}, image.Rect(-1, 0, 1, 1), image.Rect(0, 0, 32, 25)} {
		if _, err := f.Region(bad); err == nil {
			t.Fatalf("accepted region %v", bad)
		}
	}
}

type jpegErrorWriter struct{ err error }

func (w jpegErrorWriter) Write([]byte) (int, error) { return 0, w.err }

func TestEncodeErrorsAndHook(t *testing.T) {
	f := jpegFixture(13, 9, 0, RGBA)
	sentinel := errors.New("stop")
	hook := EncoderFunc(func(w io.Writer, got *Frame) error {
		if w != io.Discard || got != &f {
			t.Fatal("wrong hook arguments")
		}
		return sentinel
	})
	if err := f.Encode(io.Discard, hook); !errors.Is(err, sentinel) {
		t.Fatalf("missing encoder error: %v", err)
	}
	if err := f.Encode(jpegErrorWriter{sentinel}, nil); !errors.Is(err, sentinel) {
		t.Fatalf("missing writer error: %v", err)
	}
	for _, enc := range []Encoder{JPEG{Quality: -1}, JPEG{Quality: 101}, EncoderFunc(nil)} {
		if err := f.Encode(io.Discard, enc); err == nil {
			t.Errorf("accepted invalid encoder %T", enc)
		}
	}
	if err := f.Encode(nil, nil); err == nil {
		t.Error("accepted nil writer")
	}
	maxInt := int(^uint(0) >> 1)
	for _, bad := range []*Frame{
		nil, {},
		{Width: 13, Height: 9, Stride: 51, Pixels: f.Pixels},
		{Width: 13, Height: 9, Stride: 52, Pixels: f.Pixels[:len(f.Pixels)-1]},
		{Width: 1, Height: 1, Stride: 4, Pixels: f.Pixels, Format: PixelFormat(254)},
		{Width: maxInt, Height: 1, Stride: 52, Pixels: f.Pixels},
		{Width: 1, Height: maxInt, Stride: maxInt, Pixels: f.Pixels},
		{Width: 65536, Height: 1, Stride: 65536 * 4, Pixels: make([]byte, 65536*4)},
	} {
		if err := bad.Encode(io.Discard, nil); err == nil {
			t.Error("accepted invalid geometry")
		}
	}
}

func TestJPEGConcurrent(t *testing.T) {
	f := jpegFixture(65, 50, 5, BGRA)
	enc := JPEG{Quality: 70}
	var ref bytes.Buffer
	if err := enc.Encode(&ref, &f); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var out bytes.Buffer
			for i := 0; i < 4; i++ {
				out.Reset()
				if err := enc.Encode(&out, &f); err != nil || !bytes.Equal(ref.Bytes(), out.Bytes()) {
					t.Errorf("inconsistent concurrent encoding, err=%v", err)
					return
				}
			}
		}()
	}
	wg.Wait()
}

func BenchmarkJPEG1080p(b *testing.B) {
	for _, tc := range []struct {
		name   string
		format PixelFormat
	}{
		{"RGBA", RGBA}, {"BGRA", BGRA},
	} {
		b.Run(tc.name, func(b *testing.B) {
			f := jpegFixture(1920, 1080, 0, tc.format)
			for y := 0; y < f.Height; y++ {
				for x := 0; x < f.Width; x++ {
					f.Pixels[y*f.Stride+x*4+1] = byte(x/8 + y/4)
				}
			}
			enc := JPEG{Quality: 70}
			if err := enc.Encode(io.Discard, &f); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.SetBytes(int64(len(f.Pixels)))
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if err := enc.Encode(io.Discard, &f); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
