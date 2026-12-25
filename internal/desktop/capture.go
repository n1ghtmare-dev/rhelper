package desktop

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/jpeg"
	"image/png"

	"github.com/n1ghtmare-dev/rhelper/internal/proto"
	"golang.org/x/image/draw"
)

const (
	mimePNG  = "image/png"
	mimeJPEG = "image/jpeg"
	// jpegQuality keeps small UI text readable at a fraction of a PNG's size.
	jpegQuality = 78
)

// encodePicture shrinks frame so that its long side is at most maxSide and
// encodes it. It returns the picture and the scale (picture px / screen px).
func encodePicture(frame *image.RGBA, maxSide int, mime string) (*proto.Picture, float64, error) {
	b := frame.Bounds()
	w, h, scale := Fit(b.Dx(), b.Dy(), maxSide)
	var img image.Image = frame
	if scale != 1 {
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		// BiLinear keeps small UI text readable at a fraction of CatmullRom's cost.
		draw.BiLinear.Scale(dst, dst.Bounds(), frame, b, draw.Src, nil)
		img = dst
	}
	var buf bytes.Buffer
	var err error
	if mime == mimeJPEG {
		err = jpeg.Encode(&buf, img, &jpeg.Options{Quality: jpegQuality})
	} else {
		enc := png.Encoder{CompressionLevel: png.BestSpeed}
		mime, err = mimePNG, enc.Encode(&buf, img)
	}
	if err != nil {
		return nil, 0, err
	}
	return &proto.Picture{Mime: mime, B64: base64.StdEncoding.EncodeToString(buf.Bytes()), Width: w, Height: h}, scale, nil
}
