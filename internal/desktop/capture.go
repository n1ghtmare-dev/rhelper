package desktop

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/png"

	"golang.org/x/image/draw"
)

// encodeFrame shrinks frame so that its long side is at most maxSide and
// encodes it as base64 PNG. It returns the picture size and the scale
// (picture px / screen px).
func encodeFrame(frame *image.RGBA, maxSide int) (b64 string, w, h int, scale float64, err error) {
	b := frame.Bounds()
	w, h, scale = Fit(b.Dx(), b.Dy(), maxSide)
	var img image.Image = frame
	if scale != 1 {
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		// BiLinear keeps small UI text readable at a fraction of CatmullRom's cost.
		draw.BiLinear.Scale(dst, dst.Bounds(), frame, b, draw.Src, nil)
		img = dst
	}
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		return "", 0, 0, 0, err
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes()), w, h, scale, nil
}
