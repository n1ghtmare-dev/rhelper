//go:build ignore

// icons_gen.go draws the tray icons: icon.ico (idle, blue) and
// icon_busy.ico (AI working, orange). Each holds 16, 24, 32 and 48 px PNG
// images. Regenerate with:
//
//	go run icons_gen.go
package main

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"log"
	"math"
	"os"
)

func main() {
	write("icon.ico", color.NRGBA{0x25, 0x63, 0xEB, 0xFF})
	write("icon_busy.ico", color.NRGBA{0xF5, 0x9E, 0x0B, 0xFF})
}

// draw: a filled circle in fill with a white ring and a white center dot
// (a stylised "remote" eye), anti-aliased by 4x4 supersampling.
func draw(size int, fill color.NRGBA) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	c := float64(size) / 2
	r := c - 0.5
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			var cov, white float64
			for sy := 0; sy < 4; sy++ {
				for sx := 0; sx < 4; sx++ {
					px := float64(x) + (float64(sx)+0.5)/4
					py := float64(y) + (float64(sy)+0.5)/4
					d := math.Hypot(px-c, py-c)
					if d > r {
						continue
					}
					cov++
					if d < r*0.28 || (d > r*0.52 && d < r*0.70) {
						white++
					}
				}
			}
			if cov == 0 {
				continue
			}
			w := white / cov
			mix := func(a uint8) uint8 { return uint8(float64(a)*(1-w) + 255*w + 0.5) }
			img.SetNRGBA(x, y, color.NRGBA{mix(fill.R), mix(fill.G), mix(fill.B), uint8(255 * cov / 16)})
		}
	}
	return img
}

func write(name string, fill color.NRGBA) {
	sizes := []int{16, 24, 32, 48}
	var pngs [][]byte
	for _, s := range sizes {
		var b bytes.Buffer
		if err := png.Encode(&b, draw(s, fill)); err != nil {
			log.Fatal(err)
		}
		pngs = append(pngs, b.Bytes())
	}
	var out bytes.Buffer
	le := binary.LittleEndian
	binary.Write(&out, le, [3]uint16{0, 1, uint16(len(sizes))}) // ICONDIR
	offset := 6 + 16*len(sizes)
	for i, s := range sizes { // ICONDIRENTRY
		out.WriteByte(byte(s))
		out.WriteByte(byte(s))
		out.WriteByte(0)                   // colors
		out.WriteByte(0)                   // reserved
		binary.Write(&out, le, uint16(1))  // planes
		binary.Write(&out, le, uint16(32)) // bpp
		binary.Write(&out, le, uint32(len(pngs[i])))
		binary.Write(&out, le, uint32(offset))
		offset += len(pngs[i])
	}
	for _, p := range pngs {
		out.Write(p)
	}
	if err := os.WriteFile(name, out.Bytes(), 0o644); err != nil {
		log.Fatal(err)
	}
}
