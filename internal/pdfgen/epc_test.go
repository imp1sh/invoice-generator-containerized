package pdfgen

// The EPC QR code in the PDF is vector graphics: one filled path of
// rectangles. These tests read it back out of the PDF bytes, so they
// prove what a scanner will see without a decoder — the modules in the
// file are the modules of the code, in the right places and at the right
// size.

import (
	"bytes"
	"compress/zlib"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/imp1sh/invoice-generator-containerized/internal/config"
	"github.com/imp1sh/invoice-generator-containerized/internal/epcqr"
	"github.com/imp1sh/invoice-generator-containerized/internal/locale"
)

// contentStreams returns every Flate stream of the PDF, decompressed.
func contentStreams(t *testing.T, pdf []byte) []string {
	t.Helper()
	var streams []string
	for _, m := range regexp.MustCompile(`(?s)stream\r?\n(.*?)\r?\nendstream`).FindAllSubmatch(pdf, -1) {
		zr, err := zlib.NewReader(bytes.NewReader(m[1]))
		if err != nil {
			continue
		}
		if data, err := io.ReadAll(zr); err == nil {
			streams = append(streams, string(data))
		}
	}
	return streams
}

// rect is one rectangle of the QR path in PDF points: x1 left, x2 right,
// y1 the top edge and y2 the bottom one (PDF counts y upwards).
type rect struct{ x1, x2, y1, y2 float64 }

// qrPath finds the QR code's path in the page content: blocks of
// "x y m / x y l ×3 / h", closed by one "f". Lines, text and boxes use
// other operators, so nothing else matches.
func qrPath(t *testing.T, pdf []byte) []rect {
	t.Helper()
	block := `[\d.]+ [\d.]+ m\n(?:[\d.]+ [\d.]+ l\n){3}h\n`
	path := regexp.MustCompile(`(?m)((?:` + block + `)+)f$`)
	num := func(s string) float64 {
		v, err := strconv.ParseFloat(s, 64)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	var found [][]rect
	for _, stream := range contentStreams(t, pdf) {
		for _, m := range path.FindAllStringSubmatch(stream, -1) {
			var rects []rect
			for _, b := range regexp.MustCompile(`([\d.]+) ([\d.]+) m\n([\d.]+) ([\d.]+) l\n([\d.]+) ([\d.]+) l\n([\d.]+) ([\d.]+) l\nh\n`).FindAllStringSubmatch(m[1], -1) {
				// m(left, top) l(right, top) l(right, bottom) l(left, bottom)
				rects = append(rects, rect{x1: num(b[1]), y1: num(b[2]), x2: num(b[3]), y2: num(b[8])})
			}
			found = append(found, rects)
		}
	}
	switch len(found) {
	case 0:
		return nil
	case 1:
		return found[0]
	}
	t.Fatalf("%d filled rectangle paths in the PDF, want at most one", len(found))
	return nil
}

func generate(t *testing.T, cfg *config.Config) []byte {
	t.Helper()
	requireFonts(t, cfg)
	out := filepath.Join(t.TempDir(), "invoice.pdf")
	if err := Generate(cfg, locale.Resolve(cfg.Language, locale.Formatting{}), config.DocInvoice, out); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestGenerateDrawsTheEPCQRCode(t *testing.T) {
	cfg := sampleConfig()
	cfg.Invoice.Number = "inv-2026-001"
	code, note := epcqr.ForInvoice(cfg, config.DocInvoice, locale.Get("en"))
	if code == nil {
		t.Fatalf("the sample invoice should have a code: %s", note)
	}

	pdf := generate(t, cfg)
	rects := qrPath(t, pdf)
	if len(rects) == 0 {
		t.Fatal("the PDF has no QR code")
	}

	// Rebuild the module grid from the rectangles: the module size is the
	// height of one, the top left corner is the smallest x and the
	// largest y. Together the finder patterns reach every edge of the
	// code, so the dark modules span exactly Size x Size.
	module := rects[0].y1 - rects[0].y2
	minX, maxY := math.Inf(1), math.Inf(-1)
	for _, r := range rects {
		minX, maxY = math.Min(minX, r.x1), math.Max(maxY, r.y1)
	}
	got := make([]bool, code.Size*code.Size)
	for _, r := range rects {
		if math.Abs((r.y1-r.y2)-module) > 0.05 {
			t.Fatalf("rectangles of different heights: %v and %v", r.y1-r.y2, module)
		}
		col, row := int(math.Round((r.x1-minX)/module)), int(math.Round((maxY-r.y1)/module))
		length := int(math.Round((r.x2 - r.x1) / module))
		if col < 0 || row < 0 || row >= code.Size || col+length > code.Size {
			t.Fatalf("a rectangle at column %d, row %d, length %d is outside the %d x %d code", col, row, length, code.Size, code.Size)
		}
		for i := 0; i < length; i++ {
			got[row*code.Size+col+i] = true
		}
	}
	for y := 0; y < code.Size; y++ {
		for x := 0; x < code.Size; x++ {
			if got[y*code.Size+x] != code.Dark(x, y) {
				t.Fatalf("module %d,%d: the PDF has dark=%v, the code dark=%v — the code is mirrored, shifted or damaged",
					x, y, got[y*code.Size+x], code.Dark(x, y))
			}
		}
	}

	// 30 mm including the quiet zone: Size+8 modules of module points.
	const mmPerPoint = 25.4 / 72
	if side := module * float64(code.Size+2*epcqr.QuietZone) * mmPerPoint; math.Abs(side-30) > 0.3 {
		t.Errorf("the code with its quiet zone is %.2f mm wide, want 30", side)
	}

	// The code stands beside the totals box (the page's one stroked
	// rectangle): its quiet zone level with the top of the box, and clear
	// of the box on the left.
	boxes := regexp.MustCompile(`(?m)^([\d.]+) ([\d.]+) [\d.]+ -[\d.]+ re S$`).FindAllStringSubmatch(strings.Join(contentStreams(t, pdf), "\n"), -1)
	if len(boxes) != 1 {
		t.Fatalf("%d stroked rectangles in the PDF, want one: the totals box", len(boxes))
	}
	boxX, _ := strconv.ParseFloat(boxes[0][1], 64)
	boxTop, _ := strconv.ParseFloat(boxes[0][2], 64)
	quiet := module * epcqr.QuietZone
	if top := maxY + quiet; math.Abs(top-boxTop) > 0.05 {
		t.Errorf("the code's top is at %.2f pt, the totals box's at %.2f: not side by side", top, boxTop)
	}
	if right := minX + module*float64(code.Size) + quiet; right > boxX {
		t.Errorf("the code reaches %.2f pt, into the totals box at %.2f", right, boxX)
	}
}

func TestGenerateWithoutEPCQRCode(t *testing.T) {
	no := false
	cases := map[string]func(*config.Config){
		"epc_qr: false":        func(c *config.Config) { c.EPCQR = &no },
		"a paid invoice":       func(c *config.Config) { c.Invoice.Status = "PAID" },
		"not in EUR":           func(c *config.Config) { c.Currency = "USD" },
		"without an IBAN":      func(c *config.Config) { c.Company.Bank.IBAN = "" },
		"a mistyped IBAN":      func(c *config.Config) { c.Company.Bank.IBAN = "DE89370400440532013001" },
		"nothing to pay":       func(c *config.Config) { c.Items = nil },
		"an offer is not paid": nil, // below: generated as a quote
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := sampleConfig()
			docType := config.DocInvoice
			if mutate != nil {
				mutate(cfg)
			} else {
				docType = config.DocQuote
			}
			requireFonts(t, cfg)
			out := filepath.Join(t.TempDir(), "doc.pdf")
			if err := Generate(cfg, locale.Resolve(cfg.Language, locale.Formatting{}), docType, out); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			if rects := qrPath(t, data); len(rects) != 0 {
				t.Errorf("the PDF carries a QR code of %d rectangles", len(rects))
			}
		})
	}
}
