package main

import (
	"image"

	sf "github.com/scaredcat1891-crypto/screenforge"
)

type scene struct {
	surface sf.Surface
	dirty   image.Rectangle
	images  [2][]byte
}

func newScene(size image.Point, scenario string) *scene {
	stride := size.X * 4
	s := &scene{surface: sf.Surface{
		Rect: image.Rectangle{Max: size}, Pixels: make([]byte, stride*size.Y),
		Format: sf.RGBA, Stride: stride,
	}}
	switch scenario {
	case "static":
	case "small":
		offset := image.Pt((size.X-64)/32*16, (size.Y-64)/32*16)
		s.dirty = image.Rect(0, 0, 64, 64).Add(offset)
	case "quarter":
		s.dirty = image.Rect(0, 0, size.X/2, size.Y/2)
	case "full":
		s.dirty = s.surface.Rect
	}
	// A repeatable mix of gradients, sharp edges and fine detail. The second
	// image changes all RGB channels at every pixel while keeping alpha opaque.
	for i := range s.images {
		s.images[i] = make([]byte, len(s.surface.Pixels))
	}
	for y := 0; y < size.Y; y++ {
		for x := 0; x < size.X; x++ {
			p := y*stride + x*4
			detail := (x*17 + y*23 + x*y) % 17
			r := byte(x/4 + y/8 + detail)
			g := byte(y/3 + (x/48)*11 + detail)
			b := byte((x+y)/9 + ((x/16)^(y/16))*19)
			if y%24 < 9 && x%96 < 68 && ((x/3+y/24)^(x/5))&1 != 0 {
				r, g, b = 24, 35, 48
			}
			a, c := s.images[0][p:p+4], s.images[1][p:p+4]
			a[0], a[1], a[2], a[3] = r, g, b, 255
			c[0], c[1], c[2], c[3] = r^0xa8, g^0x64, b^0x36, 255
		}
	}
	copy(s.surface.Pixels, s.images[0])
	return s
}

func (s *scene) redraw(i int) {
	r := s.dirty
	src := s.images[i%2]
	for y := r.Min.Y; y < r.Max.Y; y++ {
		start := y*s.surface.Stride + 4*r.Min.X
		end := start + 4*r.Dx()
		copy(s.surface.Pixels[start:end], src[start:end])
	}
}
