package screenforge

import (
	"image"
	"time"
)

// Surface is borrowed until Process returns. Rect specifies physical bounds.
// Pixels starts at Rect.Min and rows are top-down. Padding is ignored.
type Surface struct {
	Rect   image.Rectangle
	Pixels []byte
	Stride int
	Format PixelFormat
}

// Processor converts, downsizes and differences a sequence of surfaces.
// Use one writer per Processor. Acquired frames may be released concurrently.
type Processor struct {
	cfg          Config
	free         chan *slot
	prev, scaled []byte
	dirty        []image.Rectangle
	input        image.Rectangle
	format       PixelFormat
	seq          uint64
	generation   uint32
	force        bool
}

// NewProcessor creates the platform-independent part of a stream.
// Target and MinInterval are not used in manual processing.
func NewProcessor(cfg Config) (*Processor, error) {
	if cfg.MaxWidth < 0 || cfg.MaxHeight < 0 || cfg.DirtyCell < 0 || cfg.DirtyCell > 1<<20 || cfg.PixelFormat > BGRA {
		return nil, ErrInvalidConfig
	}
	if cfg.DirtyCell == 0 {
		cfg.DirtyCell = 16
	}
	return &Processor{cfg: cfg, free: make(chan *slot, 2)}, nil
}

// RequestFull makes the next successful Process emit a keyframe.
func (p *Processor) RequestFull() { p.force = true }

// Process returns an owned frame and true on change or a keyframe request.
// Release every returned frame for which the second result is true.
func (p *Processor) Process(s Surface) (Frame, bool, error) {
	return p.process(s, time.Now(), false)
}

// Limit untrusted dimensions before any multiplication or allocation.
// Native DIBs have 32-bit dimensions. Cap a single plane at 256 MiB.
func dimensions(w, h int) bool {
	return w > 0 && h > 0 && w <= 1<<20 && h <= 1<<20 && w <= (64<<20)/h
}

func (p *Processor) process(s Surface, ts time.Time, opaque bool) (Frame, bool, error) {
	if p == nil || p.free == nil {
		return Frame{}, false, ErrInvalidConfig
	}
	iw, ih := s.Rect.Dx(), s.Rect.Dy()
	if s.Rect.Empty() || !dimensions(iw, ih) || s.Format > BGRA || !validLayout(iw, ih, s.Stride, len(s.Pixels)) {
		return Frame{}, false, ErrInvalidFrame
	}
	w, h := fit(iw, ih, p.cfg.MaxWidth, p.cfg.MaxHeight)
	stride := 4 * w
	size := stride * h
	src := s.Pixels
	if w != iw || h != ih || s.Stride != stride {
		p.scaled = resize(p.scaled, size)
		resample(p.scaled, s, w, h)
		src = p.scaled
	} else {
		src = src[:size]
	}
	reset := s.Rect != p.input || s.Format != p.format
	full := p.force || reset
	p.dirty = p.dirty[:0]
	if !full {
		p.dirty = diffRects(p.dirty, src, p.prev, w, h, stride, p.cfg.DirtyCell, opaque, maxDirty)
		if len(p.dirty) == 0 {
			return Frame{}, false, nil
		}
		// Limit metadata on pathological pixel-scale checkerboards.
		if len(p.dirty) > maxDirty {
			full = true
			p.dirty = p.dirty[:0]
		}
	}
	if reset {
		p.generation++
		p.input, p.format = s.Rect, s.Format
	}
	p.force = false
	p.seq++
	p.prev = resize(p.prev, size)
	copy(p.prev, src)

	var b *slot
	select {
	case b = <-p.free:
	default:
		b = &slot{free: p.free}
	}
	b.pixels = resize(b.pixels, size)
	convert(b.pixels, src, s.Format != p.cfg.PixelFormat, opaque)
	b.dirty = append(b.dirty[:0], p.dirty...)
	return Frame{Seq: p.seq, Timestamp: ts, Generation: p.generation, Rect: image.Rectangle{Min: s.Rect.Min, Max: s.Rect.Min.Add(image.Pt(w, h))},
		Width: w, Height: h, Stride: stride, Pixels: b.pixels[:size:size], Keyframe: full, Dirty: b.dirty, Format: p.cfg.PixelFormat,
		Black: isBlack(b.pixels, w, h, stride), Valid: true, owner: b, ticket: b.state.Add(1)}, true, nil
}

func resize(b []byte, n int) []byte {
	if cap(b) < n || cap(b)/4 > n {
		return make([]byte, n)
	}
	return b[:n]
}

func fit(w, h, mw, mh int) (int, int) {
	if mw == 0 || mw > w {
		mw = w
	}
	if mh == 0 || mh > h {
		mh = h
	}
	if int64(mw)*int64(h) <= int64(mh)*int64(w) {
		return mw, max(1, int(int64(mw)*int64(h)/int64(w)))
	}
	return max(1, int(int64(mh)*int64(w)/int64(h))), mh
}

func resample(out []byte, s Surface, w, h int) {
	iw, ih := s.Rect.Dx(), s.Rect.Dy()
	for y := 0; y < h; y++ {
		sy := int(int64(y) * int64(ih) / int64(h))
		row := s.Pixels[sy*s.Stride:][:iw*4]
		dst := out[y*w*4:][:w*4]
		if w == iw {
			copy(dst, row)
			continue
		}
		for x := 0; x < w; x++ {
			offset := int(int64(x)*int64(iw)/int64(w)) * 4
			copy(dst[x*4:x*4+4], row[offset:offset+4])
		}
	}
}

// Windows BI_RGB DIBs leave the high byte unspecified. Only exported pixels
// get normalized, so unchanged native surfaces do not need a conversion pass.
func convert(dst, src []byte, swap, opaque bool) {
	if !swap && !opaque {
		copy(dst, src)
		return
	}
	for i := 0; i < len(dst); i += 4 {
		a := src[i+3]
		if opaque {
			a = 255
		}
		r, g, b := src[i], src[i+1], src[i+2]
		if swap {
			r, b = b, r
		}
		dst[i+3] = a
		dst[i], dst[i+1], dst[i+2] = r, g, b
	}
}
