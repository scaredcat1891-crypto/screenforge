package screenforge

import (
	"bufio"
	"errors"
	"image"
	"image/jpeg"
	"io"
	"sync"

	"github.com/scaredcat1891-crypto/screenforge/internal/clock"
)

// Encoder synchronously writes a frame. Implementations must respect Stride,
// treat the frame as read-only, and never retain its storage after returning.
type Encoder interface {
	Encode(io.Writer, *Frame) error
}

// EncoderFunc adapts an ordinary function to Encoder.
type EncoderFunc func(io.Writer, *Frame) error

// Encode invokes fn.
func (fn EncoderFunc) Encode(w io.Writer, f *Frame) error {
	if fn == nil {
		return errors.New("screenforge: nil encoder function")
	}
	return fn(w, f)
}

// Encode invokes enc, or JPEG{} for a nil encoder. For a captured frame the
// elapsed time, including writes to w, is reflected in the capturer's Stats.
// Release the frame only after Encode returns.
func (f *Frame) Encode(w io.Writer, enc Encoder) error {
	if f == nil {
		return errEncodeFrame
	}
	started := clock.Now()
	defer func() { f.recordEncode(clock.Since(started)) }()
	if enc == nil {
		return JPEG{}.Encode(w, f)
	}
	if w == nil || !encodable(f) {
		return errEncodeFrame
	}
	return enc.Encode(w, f)
}

var errEncodeFrame = errors.New("screenforge: missing writer or invalid frame layout")

func encodable(f *Frame) bool {
	return f != nil && (f.Format == RGBA || f.Format == BGRA) &&
		validLayout(f.Width, f.Height, f.Stride, len(f.Pixels))
}

// Region borrows a rectangular view for use with an Encoder. The non-empty
// rectangle must lie entirely within [0, Width) × [0, Height). The view has
// the original stride, so padding may contain pixels outside the region.
// Read only Width*4 bytes per row. The view is read-only and has no separate
// lease or timing statistics. Keep f alive and unreleased until done.
func (f *Frame) Region(r image.Rectangle) (Frame, error) {
	if !encodable(f) || r.Empty() || !r.In(image.Rect(0, 0, f.Width, f.Height)) {
		return Frame{}, errors.New("screenforge: invalid frame region")
	}
	first := r.Min.Y*f.Stride + r.Min.X*4
	end := (r.Max.Y-1)*f.Stride + r.Max.X*4
	p := f.Pixels[first:end:end]
	return Frame{
		Seq: f.Seq, Timestamp: f.Timestamp, Generation: f.Generation,
		Rect: r.Add(f.Rect.Min), Width: r.Dx(), Height: r.Dy(),
		Stride: f.Stride, Pixels: p, Format: f.Format, Keyframe: true,
		Valid: f.Valid, Black: isBlack(p, r.Dx(), r.Dy(), f.Stride),
	}, nil
}

// JPEG encodes a complete frame or a borrowed region as a baseline 4:2:0
// JPEG. Quality ranges from 1 to 100. Zero selects the default quality (75).
// A JPEG value may be shared by concurrent callers.
type JPEG struct {
	Quality int
}

// Using a concrete image.RGBA enables image/jpeg's direct pixel path. Reuse
// both the writer buffer and any scratch space needed for BGRA conversion.
type jpegScratch struct {
	img  image.RGBA
	buf  *bufio.Writer
	rgba []byte
}

var jpegPool = sync.Pool{
	New: func() any { return &jpegScratch{buf: bufio.NewWriter(nil)} },
}

// Encode writes the entire image to w. It ignores alpha and row padding.
func (j JPEG) Encode(w io.Writer, f *Frame) error {
	if w == nil || !encodable(f) {
		return errEncodeFrame
	}
	if f.Width >= 1<<16 || f.Height >= 1<<16 {
		return errors.New("screenforge: dimensions exceed JPEG limits")
	}
	q := j.Quality
	if q < 0 || q > 100 {
		return errors.New("screenforge: JPEG quality must be 0..100")
	}
	if q == 0 {
		q = jpeg.DefaultQuality
	}

	s := jpegPool.Get().(*jpegScratch)
	defer func() {
		s.buf.Reset(nil)
		s.img = image.RGBA{}
		// Avoid retaining unusually large scratch buffers between encodes.
		if cap(s.rgba) > 32<<20 {
			s.rgba = nil
		}
		jpegPool.Put(s)
	}()
	s.buf.Reset(w)
	s.img = image.RGBA{
		Rect: image.Rect(0, 0, f.Width, f.Height),
		Pix:  f.Pixels, Stride: f.Stride,
	}
	if f.Format == BGRA {
		row := f.Width * 4
		n := row * f.Height
		if cap(s.rgba) < n {
			s.rgba = make([]byte, n)
		}
		s.img.Pix, s.img.Stride = s.rgba[:n], row
		for y := 0; y < f.Height; y++ {
			src := f.Pixels[y*f.Stride:][:row]
			dst := s.img.Pix[y*row:][:row]
			for i := 0; i < row; i += 4 {
				dst[i+3] = 255
				dst[i], dst[i+1], dst[i+2] = src[i+2], src[i+1], src[i]
			}
		}
	}
	if err := jpeg.Encode(s.buf, &s.img, &jpeg.Options{Quality: q}); err != nil {
		return err
	}
	return s.buf.Flush()
}
