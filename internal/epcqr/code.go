package epcqr

import (
	"fmt"
	"strings"

	"github.com/boombuler/barcode/qr"
)

// QuietZone is the white border around a QR code, in modules (ISO 18004
// asks for four).
const QuietZone = 4

// maxSize is the module count of a QR code of version 13, the largest the
// EPC specification allows.
const maxSize = 69

// Code is a QR code as a matrix of modules.
type Code struct {
	// Payload is the text the code carries.
	Payload string
	// Size is the number of modules on a side, without the quiet zone.
	Size int
	dark []bool // row by row: dark[y*Size+x]
}

// New encodes payload as a QR code at error correction level M, which the
// EPC specification prescribes, as UTF-8.
func New(payload string) (*Code, error) {
	barcode, err := qr.Encode(payload, qr.M, qr.Unicode)
	if err != nil {
		return nil, fmt.Errorf("encoding the EPC QR code: %w", err)
	}
	size := barcode.Bounds().Dx()
	if size > maxSize {
		return nil, fmt.Errorf("the EPC QR code would have %d modules on a side, more than the %d of version 13", size, maxSize)
	}
	code := &Code{Payload: payload, Size: size, dark: make([]bool, size*size)}
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			r, g, b, _ := barcode.At(x, y).RGBA()
			code.dark[y*size+x] = r+g+b < 3*0x8000
		}
	}
	return code, nil
}

// Dark reports whether the module in column x and row y is dark; the top
// left module is 0, 0.
func (c *Code) Dark(x, y int) bool {
	if x < 0 || y < 0 || x >= c.Size || y >= c.Size {
		return false
	}
	return c.dark[y*c.Size+x]
}

// Runs calls fn for every horizontal run of dark modules, from the top row
// down: its first column, its row and its length. Drawing runs instead of
// single modules keeps a code to a few hundred shapes.
func (c *Code) Runs(fn func(x, y, length int)) {
	for y := 0; y < c.Size; y++ {
		for x := 0; x < c.Size; {
			if !c.Dark(x, y) {
				x++
				continue
			}
			length := 1
			for c.Dark(x+length, y) {
				length++
			}
			fn(x, y, length)
			x += length
		}
	}
}

// SVG returns the code as an SVG image with its quiet zone: a white
// square and one path of black runs, size wide and high (a CSS length such
// as "30mm", which the caller must trust: it goes into the markup as it
// is). Apart from that it is made of integers only, so it is safe to put
// into a page. The viewBox counts modules, so CSS can resize it freely.
func (c *Code) SVG(size string) string {
	side := c.Size + 2*QuietZone
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" width="%s" height="%s" viewBox="0 0 %[3]d %[3]d" shape-rendering="crispEdges" role="img" aria-label="EPC QR">`, size, size, side)
	fmt.Fprintf(&b, `<rect width="%[1]d" height="%[1]d" fill="#fff"/><path fill="#000" d="`, side)
	c.Runs(func(x, y, length int) {
		fmt.Fprintf(&b, "M%d %dh%dv1h-%dz", x+QuietZone, y+QuietZone, length, length)
	})
	b.WriteString(`"/></svg>`)
	return b.String()
}
