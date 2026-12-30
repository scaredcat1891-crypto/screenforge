package screenforge_test

import (
	"fmt"
	"image"
	"image/color"
	"io"

	sf "github.com/scaredcat1891-crypto/screenforge"
)

// Process a caller-owned image, skip a duplicate and encode only the changed
// tile. A subimage borrows its parent's storage until Release.
func ExampleNewProcessor() {
	p, err := sf.NewProcessor(sf.Config{DirtyCell: 16})
	if err != nil {
		panic(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 64, 32))
	src := sf.Surface{Rect: img.Rect, Pixels: img.Pix, Stride: img.Stride, Format: sf.RGBA}
	for i := 0; i < 3; i++ {
		if i == 2 {
			img.SetRGBA(22, 17, color.RGBA{R: 200, A: 255})
		}
		f, changed, err := p.Process(src)
		if err != nil {
			panic(err)
		}
		if !changed {
			fmt.Println("unchanged")
			continue
		}
		fmt.Println(f.Seq, f.Keyframe, f.Dirty)
		enc := sf.JPEG{Quality: 70}
		if f.Keyframe {
			err = f.Encode(io.Discard, enc)
		} else {
			for _, r := range f.Dirty {
				var part sf.Frame
				part, err = f.Region(r)
				if err != nil {
					break
				}
				if err = enc.Encode(io.Discard, &part); err != nil {
					break
				}
			}
		}
		f.Release()
		if err != nil {
			panic(err)
		}
	}
	// Output:
	// 1 true []
	// unchanged
	// 2 false [(16,16)-(32,32)]
}
