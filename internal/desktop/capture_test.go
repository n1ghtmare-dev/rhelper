package desktop

import (
	"fmt"
	"image"
	"testing"

	"github.com/n1ghtmare-dev/rhelper/internal/proto"
)

// Keep the input identical across sizes and exclude screen capture and network I/O.
func BenchmarkScreenshotEncoding(b *testing.B) {
	frame := image.NewRGBA(image.Rect(0, 0, 2560, 1440))
	for y := range frame.Rect.Dy() {
		for x := range frame.Rect.Dx() {
			i := frame.PixOffset(x, y)
			frame.Pix[i] = byte(x / 8)
			frame.Pix[i+1] = byte(y / 6)
			frame.Pix[i+2] = byte((x / 20) ^ (y / 24))
			frame.Pix[i+3] = 255
		}
	}
	for _, mime := range []string{mimePNG, mimeJPEG} {
		for _, side := range []int{proto.ScreenshotDefaultSide, 800} {
			b.Run(fmt.Sprint(mime[len("image/"):], "-", side), func(b *testing.B) {
				var size int
				for b.Loop() {
					pic, _, err := encodePicture(frame, side, mime)
					if err != nil {
						b.Fatal(err)
					}
					size = len(pic.B64)
				}
				b.ReportMetric(float64(size), "base64-B/op")
			})
		}
	}
}
