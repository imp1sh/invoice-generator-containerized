// Package pdfgen implements the built-in fpdf-based invoice renderer,
// used as a fallback when Chrome/Chromium is unavailable or when explicitly
// requested. ZUGFeRD/Factur-X XML is embedded afterwards by pdfattach, the
// same way as for Chrome output.
package pdfgen

import (
	"fmt"
	"os"
	"strings"

	"github.com/go-pdf/fpdf"

	"github.com/imp1sh/invoice-generator-containerized/internal/config"
	"github.com/imp1sh/invoice-generator-containerized/internal/epcqr"
	"github.com/imp1sh/invoice-generator-containerized/internal/locale"
)

// splitLines breaks text into wrapped lines that fit within width w.
func splitLines(pdf *fpdf.Fpdf, text string, w float64) []string {
	var result []string
	for _, para := range strings.Split(text, "\n") {
		if strings.TrimSpace(para) == "" {
			continue
		}
		result = append(result, wrapText(pdf, para, w)...)
	}
	if len(result) == 0 {
		result = append(result, "")
	}
	return result
}

// wrapText splits a single paragraph into lines that fit within maxW.
func wrapText(pdf *fpdf.Fpdf, text string, maxW float64) []string {
	words := strings.Fields(text)
	if len(words) == 0 {
		return []string{""}
	}
	var lines []string
	current := ""
	for _, word := range words {
		// A word wider than the column (a URL, a ticket ID) is broken by
		// width; fpdf does not clip, so it would overprint the amounts.
		for pdf.GetStringWidth(word) > maxW {
			if current != "" {
				lines = append(lines, current)
				current = ""
			}
			n := fitRunes(pdf, word, maxW)
			lines = append(lines, string([]rune(word)[:n]))
			word = string([]rune(word)[n:])
		}
		switch {
		case current == "":
			current = word
		case pdf.GetStringWidth(current+" "+word) <= maxW:
			current += " " + word
		default:
			lines = append(lines, current)
			current = word
		}
	}
	return append(lines, current)
}

// fitRunes returns how many leading runes of word fit into maxW (at least 1).
func fitRunes(pdf *fpdf.Fpdf, word string, maxW float64) int {
	r := []rune(word)
	n := 1
	for n < len(r) && pdf.GetStringWidth(string(r[:n+1])) <= maxW {
		n++
	}
	return n
}

// nonEmpty returns the parts that are not blank, for joining with separators.
func nonEmpty(parts ...string) []string {
	var out []string
	for _, p := range parts {
		if strings.TrimSpace(p) != "" {
			out = append(out, p)
		}
	}
	return out
}

// statusColor returns the (background, text) RGB pair for a status pill,
// matching the light/dezent pill styling of the HTML template's .pill
// classes (no status falls back to a plain gray pill).
func statusColor(status string) (bg, text [3]int) {
	switch strings.ToUpper(status) {
	case "PAID":
		return [3]int{227, 244, 234}, [3]int{26, 143, 82} // light green / green
	case "OVERDUE":
		return [3]int{251, 231, 231}, [3]int{200, 53, 47} // light red / red
	default:
		return [3]int{242, 244, 246}, [3]int{118, 127, 140} // light gray / soft gray
	}
}

// Generate creates a modern invoice/quote PDF using the built-in fpdf
// renderer.
func Generate(cfg *config.Config, loc *locale.Locale, docType config.DocType, outputPath string) error {
	fontRegular, fontBold, err := config.FindFonts(cfg)
	if err != nil {
		return err
	}
	regularTTF, err := os.ReadFile(fontRegular)
	if err != nil {
		return fmt.Errorf("could not read font %s: %w", fontRegular, err)
	}
	// Read each font from its own path: fpdf resolves AddUTF8Font names
	// against a single font directory, which broke a bold font that lives
	// in a different directory than the regular one.
	boldTTF, err := os.ReadFile(fontBold)
	if err != nil {
		return fmt.Errorf("could not read font %s: %w", fontBold, err)
	}

	pdf := fpdf.New("P", "mm", "A4", "")
	pdf.AddUTF8FontFromBytes("inv", "", regularTTF)
	pdf.AddUTF8FontFromBytes("inv", "B", boldTTF)

	lm, rm := 18.0, 18.0
	// Top margin: where fpdf continues text after an automatic page break
	// (long notes/terms). With 0 it continued at the paper's top edge.
	pdf.SetMargins(lm, 14, rm)
	pdf.SetAutoPageBreak(true, 22)

	pageW, pageH := pdf.GetPageSize()
	cw := pageW - lm - rm // usable content width

	// Accent color — used sparingly: the total-due bar and nothing else.
	aR, aG, aB := locale.ParseColor(cfg.Color)

	// Ink/soft/faint/line grays, matching the HTML template's palette.
	const (
		inkR, inkG, inkB          = 28, 33, 38
		softR, softG, softB       = 118, 127, 140
		faiR, faiG, faiB          = 164, 172, 184
		lineR, lineG, lineB       = 221, 226, 232
		headBgR, headBgG, headBgB = 242, 244, 246
	)

	// Currency
	curr := cfg.Currency
	if curr == "" {
		curr = "EUR"
	}

	// Tax calculations
	netTotal := config.CalcNet(cfg.Items)
	taxAmt := config.CalcTax(netTotal, cfg.VAT)
	grossTotal := config.RoundCents(netTotal + taxAmt)

	lb := loc.Labels

	// Quote (Angebot): swap title/number/second-date-row labels for their
	// quote equivalents, and use ValidUntil instead of DueDate.
	docTitle := lb.InvoiceTitle
	docNrLabel := lb.InvoiceNr
	dateLabel := lb.InvoiceDate
	toLabel := lb.InvoiceTo
	dueDateLabel := lb.DueDate
	dueDateValue := cfg.Invoice.DueDate
	if docType == config.DocQuote {
		docTitle = lb.QuoteTitle
		docNrLabel = lb.QuoteNr
		dateLabel = lb.QuoteDate
		toLabel = lb.QuoteTo
		dueDateLabel = lb.ValidUntil
		dueDateValue = cfg.Invoice.ValidUntil
		if dueDateValue == "" {
			dueDateValue = cfg.Invoice.DueDate
		}
	}

	// ========== FOOTER ==========
	pdf.SetFooterFunc(func() {
		pdf.SetDrawColor(220, 220, 220)
		pdf.SetLineWidth(0.2)
		pdf.Line(lm, pageH-15, pageW-rm, pageH-15)
		pdf.SetFont("inv", "", 6.5)
		pdf.SetTextColor(150, 150, 150)
		co := cfg.Company
		addr := strings.Join(nonEmpty(co.Address, strings.TrimSpace(co.ZIP+" "+co.City)), ", ")
		line := strings.Join(nonEmpty(co.Name, addr, co.Email, co.Phone), "  ·  ")
		pdf.SetXY(lm, pageH-13)
		pdf.CellFormat(cw, 3.5, line, "", 0, "C", false, 0, "")
		if co.Bank.IBAN != "" {
			bic := ""
			if co.Bank.BIC != "" {
				bic = "BIC: " + co.Bank.BIC
			}
			bank := strings.Join(nonEmpty("IBAN: "+co.Bank.IBAN, bic, co.Bank.Name), "  ·  ")
			pdf.SetXY(lm, pageH-9.5)
			pdf.CellFormat(cw, 3.5, bank, "", 0, "C", false, 0, "")
		}
		pdf.SetTextColor(0, 0, 0)
	})

	pdf.AddPage()

	// ========== HEADER: plain title + logo ==========
	pdf.SetFont("inv", "B", 22)
	pdf.SetTextColor(inkR, inkG, inkB)
	pdf.SetXY(lm, 14)
	pdf.CellFormat(100, 10, docTitle, "", 0, "L", false, 0, "")

	if cfg.Logo != "" {
		if _, statErr := os.Stat(cfg.Logo); statErr == nil {
			opts := fpdf.ImageOptions{ReadDpi: true}
			info := pdf.RegisterImageOptions(cfg.Logo, opts)
			if pdf.Err() {
				// fpdf supports only PNG/JPG/GIF and keeps a failed image
				// as a sticky error that would abort the whole document
				// (e.g. the SVG logos the Chrome renderer handles fine).
				fmt.Fprintf(os.Stderr, "Note: logo skipped by the built-in renderer: %v\n", pdf.Error())
				pdf.ClearError()
			} else if info != nil {
				imgH := 14.0
				imgW := info.Width() / info.Height() * imgH
				if imgW > 60 {
					imgW = 60
					imgH = info.Height() / info.Width() * imgW
				}
				pdf.ImageOptions(cfg.Logo, pageW-rm-imgW, 14, imgW, imgH, false, opts, 0, "")
			}
		}
	}

	// ========== ONE-LINE SENDER IDENTITY ==========
	companyAddrLines := config.AddressLines(cfg.Company.Address, cfg.Company.ZIP, cfg.Company.City, cfg.Company.Country, "", cfg.Language)
	taxID, taxIDLabel := cfg.Company.VatID, lb.TaxID
	if taxID == "" {
		taxID, taxIDLabel = cfg.Company.TaxNumber, lb.TaxNumber
	}
	letterline := cfg.Company.Name
	for _, l := range companyAddrLines {
		letterline += ", " + l
	}
	if taxID != "" {
		letterline += "  ·  " + taxIDLabel + ": " + taxID
	}
	pdf.SetFont("inv", "", 8)
	pdf.SetTextColor(softR, softG, softB)
	pdf.SetXY(lm, 30)
	pdf.MultiCell(cw, 3.8, letterline, "", "L", false)

	// ========== BILL TO (left) + META (right) ==========
	topY := pdf.GetY() + 6

	// Customer lines: contact person, then Street / ZIP City / Country,
	// then VAT ID. No email/phone here — this is the postal address block.
	var custLines []string
	if cfg.Customer.Contact != "" {
		custLines = append(custLines, cfg.Customer.Contact)
	}
	custLines = append(custLines, config.AddressLines(
		cfg.Customer.Address, cfg.Customer.ZIP, cfg.Customer.City,
		cfg.Customer.Country, cfg.Customer.CountryName, cfg.Language,
	)...)
	if cfg.Customer.VatID != "" {
		custLines = append(custLines, lb.TaxID+": "+cfg.Customer.VatID)
	}

	pdf.SetFont("inv", "B", 9)
	pdf.SetTextColor(inkR, inkG, inkB)
	pdf.SetXY(lm, topY)
	pdf.CellFormat(cw*0.5, 4.5, toLabel, "", 2, "L", false, 0, "")

	pdf.SetFont("inv", "", 10.5)
	pdf.SetX(lm)
	pdf.CellFormat(cw*0.5, 5, cfg.Customer.Name, "", 2, "L", false, 0, "")

	pdf.SetFont("inv", "", 9)
	pdf.SetTextColor(softR, softG, softB)
	for _, line := range custLines {
		pdf.SetX(lm)
		pdf.CellFormat(cw*0.5, 4.3, line, "", 2, "L", false, 0, "")
	}
	billToBottomY := pdf.GetY()

	// Meta block: right-aligned mini table of label/value rows.
	metaW := 62.0
	metaX := pageW - rm - metaW
	metaY := topY
	type detRow struct{ label, value string }
	details := []detRow{
		{docNrLabel, string(cfg.Invoice.Number)},
		{dateLabel, loc.FormatDate(cfg.Invoice.Date)},
		{dueDateLabel, loc.FormatDate(dueDateValue)},
	}
	for _, d := range details {
		pdf.SetXY(metaX, metaY)
		pdf.SetFont("inv", "", 8.5)
		pdf.SetTextColor(softR, softG, softB)
		pdf.CellFormat(metaW*0.5, 5, d.label, "", 0, "L", false, 0, "")
		pdf.SetFont("inv", "B", 8.5)
		pdf.SetTextColor(inkR, inkG, inkB)
		pdf.CellFormat(metaW*0.5, 5, d.value, "", 0, "R", false, 0, "")
		metaY += 5.5
	}
	if cfg.Invoice.Status != "" {
		bg, txt := statusColor(cfg.Invoice.Status)
		badgeText := "  " + cfg.Invoice.Status + "  "
		pdf.SetFont("inv", "B", 7.5)
		badgeW := pdf.GetStringWidth(badgeText) + 2
		badgeX := metaX + metaW - badgeW
		pdf.SetFillColor(bg[0], bg[1], bg[2])
		pdf.RoundedRect(badgeX, metaY, badgeW, 5.5, 2.5, "1234", "F")
		pdf.SetTextColor(txt[0], txt[1], txt[2])
		pdf.SetXY(badgeX, metaY+0.4)
		pdf.CellFormat(badgeW, 5, badgeText, "", 0, "C", false, 0, "")
		metaY += 7
	}

	// ========== ITEMS TABLE ==========
	tableY := billToBottomY
	if metaY > tableY {
		tableY = metaY
	}
	tableY += 10
	pdf.SetY(tableY)

	// Column widths: description, qty, unit price, amount
	colW := []float64{90, 18, 33, 33} // = 174

	// Table header: light gray background, bold black uppercase labels —
	// matching the HTML template's thead styling.
	drawTableHdr := func() {
		y := pdf.GetY()
		pdf.SetFillColor(headBgR, headBgG, headBgB)
		pdf.Rect(lm, y, cw, 7, "F")
		pdf.SetTextColor(inkR, inkG, inkB)
		pdf.SetFont("inv", "B", 7.5)
		hdrs := []string{lb.Description, lb.Quantity, lb.UnitPrice, lb.Amount}
		aligns := []string{"L", "R", "R", "R"}
		x := lm
		for i, h := range hdrs {
			pdf.SetXY(x+2, y+0.5)
			pdf.CellFormat(colW[i]-4, 6, strings.ToUpper(h), "", 0, aligns[i], false, 0, "")
			x += colW[i]
		}
		pdf.SetDrawColor(lineR, lineG, lineB)
		pdf.SetLineWidth(0.2)
		pdf.Line(lm, y+7, lm+cw, y+7)
		pdf.SetXY(lm, y+7)
	}
	drawTableHdr()

	lineH := 4.0

	// Data rows with alternating backgrounds
	for _, item := range cfg.Items {
		amount := config.LineTotal(item)

		descW := colW[0] - 6
		pdf.SetFont("inv", "B", 7.5)
		titleLines := splitLines(pdf, item.Description, descW)
		var detLines []string
		if item.Details != "" {
			pdf.SetFont("inv", "", 7.5)
			detLines = splitLines(pdf, strings.TrimSpace(item.Details), descW)
		}
		if service := config.ServiceLine(item, loc); service != "" {
			pdf.SetFont("inv", "", 7.5)
			detLines = append(detLines, splitLines(pdf, service, descW)...)
		}

		nLines := len(titleLines) + len(detLines)
		rowH := float64(nLines)*lineH + 4

		// A row taller than a fresh page (very long details) can't be kept
		// together: it starts on the current page and its text lines break
		// across pages. Placing such lines at absolute positions past the
		// page bottom made fpdf add one page per remaining line.
		const tableTop = 14.0
		bottom := pageH - 25
		fits := tableTop+7+rowH <= bottom

		// Page break check
		if (fits && pdf.GetY()+rowH > bottom) || (!fits && pdf.GetY()+2*lineH+4 > bottom) {
			pdf.AddPage()
			pdf.SetY(tableTop)
			drawTableHdr()
		}

		x0, y0 := lm, pdf.GetY()

		// Numeric columns: vertically centered, or at the top of a row that
		// spans pages.
		numY := y0 + 2
		if fits {
			numY = y0 + (rowH-lineH)/2
		}
		pdf.SetFont("inv", "", 7.5)
		pdf.SetTextColor(inkR, inkG, inkB)

		x := x0 + colW[0]
		pdf.SetXY(x, numY)
		pdf.CellFormat(colW[1]-4, lineH, loc.FormatQuantity(item.Quantity), "", 0, "R", false, 0, "")

		x += colW[1]
		pdf.SetXY(x, numY)
		pdf.CellFormat(colW[2]-4, lineH, loc.FormatPrice(item.Price, curr), "", 0, "R", false, 0, "")

		x += colW[2]
		pdf.SetXY(x, numY)
		pdf.SetFont("inv", "B", 7.5)
		pdf.CellFormat(colW[3]-4, lineH, loc.FormatCurrency(amount, curr), "", 0, "R", false, 0, "")

		// Description text
		yy := y0 + 2
		drawLines := func(lines []string) {
			for _, l := range lines {
				if yy+lineH > bottom {
					pdf.AddPage()
					pdf.SetY(tableTop)
					drawTableHdr()
					yy = pdf.GetY() + 2
				}
				pdf.SetXY(x0+2, yy)
				pdf.CellFormat(descW, lineH, l, "", 0, "L", false, 0, "")
				yy += lineH
			}
		}
		pdf.SetFont("inv", "", 7.5)
		pdf.SetTextColor(inkR, inkG, inkB)
		drawLines(titleLines)
		if len(detLines) > 0 {
			pdf.SetTextColor(softR, softG, softB)
			drawLines(detLines)
		}

		// Hairline row separator (no zebra striping) — matching the
		// HTML template's plain, quiet table rows.
		rowEnd := yy + 2
		pdf.SetDrawColor(lineR, lineG, lineB)
		pdf.SetLineWidth(0.15)
		pdf.Line(x0, rowEnd, x0+cw, rowEnd)

		pdf.SetXY(x0, rowEnd)
	}

	// ========== SUMMARY SECTION ==========
	// A bordered box (matching the HTML template's .sum) with plain
	// subtotal/tax rows and a solid-accent "total due" row at the bottom.
	// At its left, when the invoice has one, the EPC QR code that a banking
	// app scans to pay that total. The space beside the box is empty and
	// the box nearly as tall as the code, so the code costs little height.
	sumW := 78.0
	sumX := pageW - rm - sumW
	sumY := pdf.GetY() + 4

	sumRowH := 7.0
	totalBarH := 8.0
	boxH := totalBarH
	if config.VATApplies(cfg.VAT) {
		boxH += sumRowH * 2
	}
	epc, _ := epcqr.ForInvoice(cfg, docType, loc)
	rowH := boxH
	if epc != nil {
		rowH = max(boxH, epcSize)
	}

	// Page break check: the box and the code move together.
	if sumY+rowH > pageH-25 {
		pdf.AddPage()
		sumY = 14
	}

	boxY := sumY
	if epc != nil {
		pdf.SetTextColor(softR, softG, softB)
		drawEPCBlock(pdf, epc, lb.EPCQR, lm, boxY)
	}
	sumLabelW := sumW * 0.55
	sumValueW := sumW * 0.45

	if config.VATApplies(cfg.VAT) {
		pdf.SetDrawColor(lineR, lineG, lineB)
		pdf.SetLineWidth(0.2)

		// Subtotal row
		pdf.SetXY(sumX+4, sumY+1.5)
		pdf.SetFont("inv", "B", 8)
		pdf.SetTextColor(softR, softG, softB)
		pdf.CellFormat(sumLabelW-4, sumRowH-3, lb.Subtotal, "", 0, "L", false, 0, "")
		pdf.SetTextColor(inkR, inkG, inkB)
		pdf.CellFormat(sumValueW-4, sumRowH-3, loc.FormatCurrency(netTotal, curr), "", 0, "R", false, 0, "")
		pdf.Line(sumX, sumY+sumRowH, sumX+sumW, sumY+sumRowH)
		sumY += sumRowH

		// Tax row
		taxLabel := fmt.Sprintf("%s (%s%%)", lb.Tax, loc.FormatQuantity(cfg.VAT.Rate))
		pdf.SetXY(sumX+4, sumY+1.5)
		pdf.SetTextColor(softR, softG, softB)
		pdf.CellFormat(sumLabelW-4, sumRowH-3, taxLabel, "", 0, "L", false, 0, "")
		pdf.SetTextColor(inkR, inkG, inkB)
		pdf.CellFormat(sumValueW-4, sumRowH-3, loc.FormatCurrency(taxAmt, curr), "", 0, "R", false, 0, "")
		pdf.Line(sumX, sumY+sumRowH, sumX+sumW, sumY+sumRowH)
		sumY += sumRowH
	}

	// Grand total row (solid accent background, white text)
	pdf.SetFillColor(aR, aG, aB)
	pdf.Rect(sumX, sumY, sumW, totalBarH, "F")
	pdf.SetFont("inv", "B", 9.5)
	pdf.SetTextColor(255, 255, 255)
	pdf.SetXY(sumX+4, sumY+0.5)
	pdf.CellFormat(sumLabelW-4, totalBarH-1, lb.Total, "", 0, "L", false, 0, "")
	pdf.CellFormat(sumValueW-4, totalBarH-1, loc.FormatCurrency(grossTotal, curr), "", 0, "R", false, 0, "")
	sumY += totalBarH

	// Outer box border
	pdf.SetDrawColor(lineR, lineG, lineB)
	pdf.SetLineWidth(0.2)
	pdf.Rect(sumX, boxY, sumW, sumY-boxY, "D")

	pdf.SetY(boxY + rowH + 3)

	// ========== TAX NOTICE (small business exemption etc.) ==========
	// followed by the time of supply for undated items.
	for _, notice := range []string{cfg.Notice, config.ServiceNote(cfg, loc, docType)} {
		if notice == "" {
			continue
		}
		nY := pdf.GetY() + 2
		if nY > pageH-30 {
			pdf.AddPage()
			nY = 14
		}
		pdf.SetXY(lm, nY)
		pdf.SetFont("inv", "", 7)
		pdf.SetTextColor(130, 130, 130)
		pdf.MultiCell(cw, 3.5, notice, "", "L", false)
	}

	// ========== NOTES ==========
	if cfg.Notes != "" {
		notesY := pdf.GetY() + 4
		if notesY > pageH-35 {
			pdf.AddPage()
			notesY = 14
		}

		pdf.SetFont("inv", "B", 7.5)
		pdf.SetTextColor(faiR, faiG, faiB)
		pdf.SetXY(lm, notesY)
		pdf.CellFormat(cw, 4, strings.ToUpper(lb.Notes), "", 0, "L", false, 0, "")
		notesY += 5

		pdf.SetFont("inv", "", 8.5)
		pdf.SetTextColor(softR, softG, softB)
		pdf.SetXY(lm, notesY)
		pdf.MultiCell(cw, 4.5, cfg.Notes, "", "L", false)
	}

	// ========== PAYMENT NOTE ==========
	// Plain sentence, no heading/box — bank details already live in the
	// page footer, so this is just the terms (and method, if set). An
	// offer carries its own terms instead.
	payTerms, payMethod := cfg.PayTerms, cfg.PayMethod
	if docType == config.DocQuote {
		payTerms, payMethod = cfg.OfferTerms, ""
	}
	if payTerms != "" || payMethod != "" {
		payNote := payTerms
		if payMethod != "" {
			if payNote != "" {
				payNote += " "
			}
			payNote += payMethod + "."
		}
		payY := pdf.GetY() + 5
		if payY > pageH-30 {
			pdf.AddPage()
			payY = 14
		}
		pdf.SetXY(lm, payY)
		pdf.SetFont("inv", "", 8)
		pdf.SetTextColor(90, 90, 90)
		pdf.MultiCell(cw, 4, payNote, "", "L", false)
	}

	return pdf.OutputFileAndClose(outputPath)
}

// The EPC QR code: 30 mm square with its quiet zone, about 0.6 mm a
// module. Its caption stands at its right, at most epcCaptionW wide.
const (
	epcSize     = 30.0
	epcGap      = 4.0
	epcCaptionW = 45.0
)

// drawEPCBlock draws the EPC QR code with its top left corner at x, y and
// its caption, in the current text colour, at its right: the caption's
// last line level with the bottom of the code's dark modules, so that it
// reads as the code's caption.
func drawEPCBlock(pdf *fpdf.Fpdf, code *epcqr.Code, caption string, x, y float64) {
	drawEPCQR(pdf, code, x, y, epcSize)
	const fontSize, lineH = 6.5, 3.0
	pdf.SetFont("inv", "", fontSize)
	lines := splitLines(pdf, caption, epcCaptionW)
	quiet := epcSize / float64(code.Size+2*epcqr.QuietZone) * epcqr.QuietZone
	pdf.SetXY(x+epcSize+epcGap, y+epcSize-quiet-float64(len(lines))*lineH)
	pdf.MultiCell(epcCaptionW, lineH, caption, "", "L", false)
}

// drawEPCQR draws an EPC QR code, its quiet zone included, in the square
// of the given size (mm) whose top left corner is x, y. The dark modules
// are one filled path of runs, so neighbouring modules leave no seams
// when a viewer anti-aliases the page.
func drawEPCQR(pdf *fpdf.Fpdf, code *epcqr.Code, x, y, size float64) {
	module := size / float64(code.Size+2*epcqr.QuietZone)
	pdf.SetFillColor(0, 0, 0)
	code.Runs(func(cx, cy, length int) {
		left := x + float64(cx+epcqr.QuietZone)*module
		top := y + float64(cy+epcqr.QuietZone)*module
		right := left + float64(length)*module
		bottom := top + module
		pdf.MoveTo(left, top)
		pdf.LineTo(right, top)
		pdf.LineTo(right, bottom)
		pdf.LineTo(left, bottom)
		pdf.ClosePath()
	})
	pdf.DrawPath("F")
}
