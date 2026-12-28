//go:build ignore

package main

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
)

// sampleLogo evaluates the MCP Gate Option A monochrome logo at normalized 64x64 coordinates.
func sampleLogo(x, y float64) (r, g, b, a uint8) {
	// Rounded square background (#0a0a0a, rx=12 on 64x64).
	const rad = 12.0
	inBg := true
	if x < rad && y < rad {
		inBg = math.Hypot(x-rad, y-rad) <= rad
	} else if x > 64-rad && y < rad {
		inBg = math.Hypot(x-(64-rad), y-rad) <= rad
	} else if x < rad && y > 64-rad {
		inBg = math.Hypot(x-rad, y-(64-rad)) <= rad
	} else if x > 64-rad && y > 64-rad {
		inBg = math.Hypot(x-(64-rad), y-(64-rad)) <= rad
	}
	if !inBg {
		return 0, 0, 0, 0
	}

	white := false
	// Top lintel
	if x >= 12 && x <= 52 && y >= 14 && y <= 21 {
		white = true
	}
	// Left & right pillars
	if (x >= 15 && x <= 24 || x >= 40 && x <= 49) && y >= 21 && y <= 50 {
		white = true
	}
	// Dark cutouts on inner pillar faces
	if (x >= 20 && x <= 24 || x >= 40 && x <= 44) && y >= 31.5 && y <= 40.5 {
		white = false
	}
	// Horizontal bridge bar
	if x >= 20 && x <= 44 && y >= 33.75 && y <= 38.25 {
		white = true
	}
	// Outer white diamond centered at (32, 36), radius 6.5
	d := math.Abs(x-32) + math.Abs(y-36)
	if d <= 6.5 {
		white = true
	}
	// Inner dark diamond centered at (32, 36), radius 3.0
	if d <= 3.0 {
		white = false
	}

	if white {
		return 0xfa, 0xfa, 0xfa, 0xff
	}
	return 0x0a, 0x0a, 0x0a, 0xff
}

func renderPNG(size int) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	const ss = 4 // 4x4 supersampling for crisp anti-aliased edges
	for py := 0; py < size; py++ {
		for px := 0; px < size; px++ {
			var sr, sg, sb, sa uint32
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					u := (float64(px) + (float64(sx)+0.5)/ss) * 64.0 / float64(size)
					v := (float64(py) + (float64(sy)+0.5)/ss) * 64.0 / float64(size)
					r, g, b, a := sampleLogo(u, v)
					sr += uint32(r) * uint32(a)
					sg += uint32(g) * uint32(a)
					sb += uint32(b) * uint32(a)
					sa += uint32(a)
				}
			}
			const samples = ss * ss
			aAvg := uint8((sa + samples/2) / samples)
			if sa == 0 {
				img.SetNRGBA(px, py, color.NRGBA{0, 0, 0, 0})
			} else {
				img.SetNRGBA(px, py, color.NRGBA{
					R: uint8((sr + sa/2) / sa),
					G: uint8((sg + sa/2) / sa),
					B: uint8((sb + sa/2) / sa),
					A: aAvg,
				})
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

// buildICO wraps PNG images in a standard multi-size ICO container.
func buildICO(entries []struct {
	size int
	data []byte
},
) []byte {
	var buf bytes.Buffer
	// ICONDIR header: reserved=0, type=1 (ICO), count=len(entries)
	_ = binary.Write(&buf, binary.LittleEndian, uint16(0))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(len(entries)))

	offset := uint32(6 + 16*len(entries))
	for _, e := range entries {
		dim := uint8(e.size)
		if e.size >= 256 {
			dim = 0
		}
		buf.WriteByte(dim)                                      // width
		buf.WriteByte(dim)                                      // height
		buf.WriteByte(0)                                        // color palette
		buf.WriteByte(0)                                        // reserved
		_ = binary.Write(&buf, binary.LittleEndian, uint16(1))  // planes
		_ = binary.Write(&buf, binary.LittleEndian, uint16(32)) // bpp
		_ = binary.Write(&buf, binary.LittleEndian, uint32(len(e.data)))
		_ = binary.Write(&buf, binary.LittleEndian, offset)
		offset += uint32(len(e.data))
	}
	for _, e := range entries {
		buf.Write(e.data)
	}
	return buf.Bytes()
}

func main() {
	png192 := renderPNG(192)
	if err := os.WriteFile("internal/dashboard/icon.png", png192, 0o644); err != nil {
		panic(err)
	}
	ico := buildICO([]struct {
		size int
		data []byte
	}{
		{size: 32, data: renderPNG(32)},
		{size: 64, data: renderPNG(64)},
	})
	if err := os.WriteFile("internal/dashboard/favicon.ico", ico, 0o644); err != nil {
		panic(err)
	}
}
