package screenforge

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
)

// Only the visible part of the last row has to fit. A subimage can end at
// the last pixel of its parent. Divide first to avoid integer overflow.
func validLayout(w, h, stride, length int) bool {
	return w > 0 && h > 0 && w <= stride/4 && length >= w*4 &&
		h-1 <= (length-w*4)/stride
}

// dirtyRects compares two valid images with the same layout. Rectangles are
// local to the image. Each run of dirty tiles extends the previous band only
// if both horizontal edges match, so the cover is exact and non-overlapping.
func dirtyRects(dst []image.Rectangle, cur, prev []byte, width, height, stride, cell int) []image.Rectangle {
	return diffRects(dst, cur, prev, width, height, stride, cell, false, 0)
}

const maxDirty = 4096

// Windows DIB alpha is reserved. The raw comparison is fastest for identical
// rows. If only alpha varies, preserve the displayed RGB baseline.
func equalPixels(a, b []byte, opaque bool) bool {
	if bytes.Equal(a, b) {
		return true
	}
	if !opaque {
		return false
	}
	for len(a) >= 8 {
		if (binary.LittleEndian.Uint64(a)^binary.LittleEndian.Uint64(b))&0x00ffffff00ffffff != 0 {
			return false
		}
		a, b = a[8:], b[8:]
	}
	return len(a) == 0 || (binary.LittleEndian.Uint32(a)^binary.LittleEndian.Uint32(b))&0xffffff == 0
}

func diffRects(dst []image.Rectangle, cur, prev []byte, width, height, stride, cell int, opaque bool, limit int) []image.Rectangle {
	dst = dst[:0]
	if len(prev) == 0 {
		return append(dst, image.Rect(0, 0, width, height))
	}
	rowBytes := width * 4
	if stride == rowBytes {
		n := stride * height
		if bytes.Equal(cur[:n], prev[:n]) {
			return dst
		}
	}

	// Keep scratch storage on the stack for up to 8192 pixels at cell=16.
	cols := 1 + (width-1)/cell
	var marks [512]bool
	var starts [512]int
	marked, last := marks[:], starts[:]
	if cols > len(marks) {
		marked, last = make([]bool, cols), make([]int, cols)
	} else {
		marked, last = marked[:cols], last[:cols]
	}

	for top := 0; top < height; {
		bottom := top + min(cell, height-top)
		clear(marked)
		count := 0
		for y := top; y < bottom && count < cols; y++ {
			off := y * stride
			a, b := cur[off:off+rowBytes], prev[off:off+rowBytes]
			if equalPixels(a, b, opaque) {
				continue
			}
			for i, dirty := range marked {
				if !dirty {
					x := i * cell
					end := x + min(cell, width-x)
					if !equalPixels(a[x*4:end*4], b[x*4:end*4], opaque) {
						marked[i] = true
						count++
					}
				}
			}
		}

		for i := 0; count > 0; {
			if !marked[i] {
				i++
				continue
			}
			first := i
			for i < cols && marked[i] {
				i++
				count--
			}
			xend := width
			if i < cols {
				xend = i * cell
			}
			// A zero entry means no previous run began in this column.
			if k := last[first] - 1; k >= 0 && dst[k].Max == image.Pt(xend, top) {
				dst[k].Max.Y = bottom
			} else {
				dst = append(dst, image.Rect(first*cell, top, xend, bottom))
				if limit > 0 && len(dst) > limit {
					return dst
				}
				last[first] = len(dst)
			}
		}
		top = bottom
	}
	return dst
}

// isBlack ignores alpha and row padding in either supported byte order.
func isBlack(p []byte, w, h, stride int) bool {
	if !validLayout(w, h, stride, len(p)) {
		return false
	}
	for y := 0; y < h; y++ {
		row := p[y*stride:][:w*4]
		for len(row) >= 8 {
			if binary.LittleEndian.Uint64(row)&0x00ffffff00ffffff != 0 {
				return false
			}
			row = row[8:]
		}
		if len(row) != 0 && row[0]|row[1]|row[2] != 0 {
			return false
		}
	}
	return true
}

var errComposite = errors.New("screenforge: invalid destination or RGBA patch")

// Composite blends patch over f in place using premultiplied source-over.
// at is the frame-local destination for patch.Bounds().Min. Pixels outside
// the frame are clipped. The caller must exclusively own the unreleased frame.
// The patch is read-only and must not alias f.Pixels.
//
// A changed patch updates Black and extends Dirty on a delta frame. Valid
// still describes the original capture. An overlay is local to this frame:
// apply it again to subsequent frames as needed and account for its old
// location when moving or removing it in a delta stream.
func Composite(f *Frame, patch *image.RGBA, at image.Point) error {
	if f == nil || patch == nil || (f.Format != RGBA && f.Format != BGRA) ||
		!validLayout(f.Width, f.Height, f.Stride, len(f.Pixels)) {
		return errComposite
	}
	pw, ph := patch.Rect.Dx(), patch.Rect.Dy()
	if patch.Rect.Min.X > patch.Rect.Max.X || patch.Rect.Min.Y > patch.Rect.Max.Y {
		return errComposite
	}
	if pw == 0 || ph == 0 {
		return nil
	}
	if !validLayout(pw, ph, patch.Stride, len(patch.Pix)) {
		return errComposite
	}
	// Reject disjoint placements before adding dimensions to untrusted coordinates.
	if at.X >= f.Width || at.Y >= f.Height || at.X <= -pw || at.Y <= -ph {
		return nil
	}
	r := image.Rectangle{Min: at, Max: at.Add(image.Pt(pw, ph))}.Intersect(image.Rect(0, 0, f.Width, f.Height))
	red, blue := 0, 2
	if f.Format == BGRA {
		red, blue = blue, red
	}
	changed := false
	for y := r.Min.Y; y < r.Max.Y; y++ {
		src := patch.Pix[(y-at.Y)*patch.Stride+(r.Min.X-at.X)*4:][:r.Dx()*4]
		dst := f.Pixels[y*f.Stride+r.Min.X*4:][:r.Dx()*4]
		for len(src) != 0 {
			a := src[3]
			if a != 0 {
				s0, s1, s2 := src[red], src[1], src[blue]
				if a != 255 {
					inv := uint32(255 - a)
					s0 = over(s0, dst[0], inv)
					s1 = over(s1, dst[1], inv)
					s2 = over(s2, dst[2], inv)
					a = over(a, dst[3], inv)
				}
				if dst[0] != s0 || dst[1] != s1 || dst[2] != s2 || dst[3] != a {
					dst[0], dst[1], dst[2], dst[3] = s0, s1, s2, a
					changed = true
				}
			}
			src, dst = src[4:], dst[4:]
		}
	}
	if !changed {
		return nil
	}
	f.Black = isBlack(f.Pixels, f.Width, f.Height, f.Stride)
	if !f.Keyframe {
		for _, d := range f.Dirty {
			if r.In(d) {
				return nil
			}
		}
		f.Dirty = append(f.Dirty, r)
	}
	return nil
}

// Match image/draw's 16-bit intermediate precision for 8-bit components.
func over(src, dst byte, inv uint32) byte {
	return byte((uint32(src)*257 + uint32(dst)*inv*257/255) >> 8)
}
