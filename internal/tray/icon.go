package tray

import (
	"encoding/binary"
	"math"
)

// BuildIconICO creates a crisp 32x32 32bpp RGBA Windows .ico in memory:
// dark slate rounded square (#0B0F19) with a glowing cyan/blue ring and emerald spark.
func BuildIconICO() []byte {
	const w, h = 32, 32
	pixBytes := w * h * 4
	maskRowBytes := ((w + 31) / 32) * 4 // 4 bytes per row for 32px
	maskBytes := maskRowBytes * h
	dibHeaderSize := 40
	imageSize := dibHeaderSize + pixBytes + maskBytes

	buf := make([]byte, 6+16+imageSize)
	// ICONDIR
	binary.LittleEndian.PutUint16(buf[0:2], 0) // reserved
	binary.LittleEndian.PutUint16(buf[2:4], 1) // type = ICO
	binary.LittleEndian.PutUint16(buf[4:6], 1) // count = 1

	// ICONDIRENTRY
	buf[6] = w
	buf[7] = h
	buf[8] = 0
	buf[9] = 0
	binary.LittleEndian.PutUint16(buf[10:12], 1)
	binary.LittleEndian.PutUint16(buf[12:14], 32)
	binary.LittleEndian.PutUint32(buf[14:18], uint32(imageSize))
	binary.LittleEndian.PutUint32(buf[18:22], 22)

	// BITMAPINFOHEADER
	off := 22
	binary.LittleEndian.PutUint32(buf[off:off+4], uint32(dibHeaderSize))
	binary.LittleEndian.PutUint32(buf[off+4:off+8], uint32(w))
	binary.LittleEndian.PutUint32(buf[off+8:off+12], uint32(h*2))
	binary.LittleEndian.PutUint16(buf[off+12:off+14], 1)
	binary.LittleEndian.PutUint16(buf[off+14:off+16], 32)
	binary.LittleEndian.PutUint32(buf[off+20:off+24], uint32(pixBytes+maskBytes))

	pixOff := off + dibHeaderSize
	for y := 0; y < h; y++ {
		// BMP pixels are bottom-up
		srcY := h - 1 - y
		for x := 0; x < w; x++ {
			dx := float64(x) - 15.5
			dy := float64(srcY) - 15.5
			// Rounded square SDF
			rx := math.Max(math.Abs(dx)-10.5, 0)
			ry := math.Max(math.Abs(dy)-10.5, 0)
			sd := math.Sqrt(rx*rx+ry*ry) - 4.5

			var r, g, b, a uint8
			if sd <= 0.5 {
				// Alpha edge anti-aliasing
				alpha := 1.0
				if sd > -0.5 {
					alpha = 0.5 - sd
				}
				a = uint8(math.Round(alpha * 255))

				// Background slate gradient (#0F172A -> #1E293B)
				t := float64(x+srcY) / 62.0
				r = uint8(13 + t*14)
				g = uint8(22 + t*18)
				b = uint8(42 + t*24)

				// Crisp cyan/blue rim
				if sd > -1.8 {
					r, g, b = 59, 130, 246
				}

				// Stylized upward growth arrow / cloud spark in center
				nx := dx / 9.0
				ny := dy / 9.0
				// Cloud base / diamond + upward spark
				distCenter := math.Sqrt(nx*nx + ny*ny)
				if distCenter < 0.72 {
					// Diagonal growth arc
					if math.Abs(nx+ny*0.6) < 0.20 || (ny > 0.10 && math.Abs(nx) < 0.52 && ny < 0.42) {
						r, g, b = 16, 185, 129 // emerald #10B981
					} else if math.Sqrt((nx-0.28)*(nx-0.28)+(ny+0.28)*(ny+0.28)) < 0.25 {
						r, g, b = 6, 182, 212 // cyan #06B6D4
					}
				}
			}
			idx := pixOff + (y*w+x)*4
			buf[idx+0] = b
			buf[idx+1] = g
			buf[idx+2] = r
			buf[idx+3] = a
		}
	}
	return buf
}
