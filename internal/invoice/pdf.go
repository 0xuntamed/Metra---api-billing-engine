package invoice

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/signintech/gopdf"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/sfnt"

	"github.com/untamedbilal/metra/internal/money"
)

// PDF renders an invoice for people (FR-INV-08). The canonical JSON, not the
// PDF, is the record: the PDF prints the content hash so a reader can check
// it. Text uses the Go fonts (BSD license, Latin, Greek, Cyrillic);
// characters outside them print as "?".
func (s *Service) PDF(ctx context.Context, tenantID, id uuid.UUID) ([]byte, error) {
	inv, err := s.Get(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	tenant, err := s.tenants.GetTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	cur, ok := money.Lookup(inv.Currency)
	if !ok {
		return nil, fmt.Errorf("invoice currency %q is not in the ISO 4217 table", inv.Currency)
	}

	r, err := newRenderer()
	if err != nil {
		return nil, err
	}
	mark := ""
	switch {
	case inv.Void != nil:
		mark = "VOID"
	case inv.Status == StatusDraft:
		mark = "DRAFT"
	}
	r.pdf.SetInfo(gopdf.PdfInfo{
		Title:   strings.TrimSpace("Invoice " + inv.ID.String() + " " + mark),
		Subject: "content_hash " + inv.ContentHash,
		Creator: "Metra",
	})

	r.text(18, 50, 50, tenant.Name)
	if mark != "" {
		r.color(200, 30, 30)
		r.text(18, 450, 50, mark)
		r.color(0, 0, 0)
	}
	r.text(10, 50, 80, "Invoice "+inv.ID.String())
	r.text(10, 50, 95, "Customer: "+inv.CustomerExternalID)
	r.text(10, 50, 110, fmt.Sprintf("Period: %s to %s (UTC)",
		inv.PeriodStart.UTC().Format("2006-01-02"), inv.PeriodEnd.UTC().Format("2006-01-02")))
	r.text(10, 50, 125, "Usage counted up to: "+inv.CutoffAt.UTC().Format("2006-01-02 15:04:05")+" UTC")
	if inv.FinalizedAt != nil {
		r.text(10, 50, 140, "Finalized: "+inv.FinalizedAt.UTC().Format("2006-01-02 15:04:05")+" UTC")
	}
	if inv.Void != nil {
		r.text(10, 50, 155, "Voided: "+inv.Void.VoidedAt.UTC().Format("2006-01-02")+" ("+inv.Void.Reason+")")
	}

	y := 190.0
	r.text(10, 50, y, "Description")
	r.text(10, 330, y, "Quantity")
	r.text(10, 450, y, "Amount")
	r.pdf.Line(50, y+14, 545, y+14)
	y += 24
	for _, l := range inv.Lines {
		if y > 760 {
			r.pdf.AddPage()
			y = 50
		}
		desc := l.Description
		if len(partsOf(inv.Lines)) > 1 {
			desc += fmt.Sprintf(" (%s to %s)", l.PartStart.UTC().Format("01-02"), l.PartEnd.UTC().Format("01-02"))
		}
		r.text(9, 50, y, desc)
		r.text(9, 330, y, l.Quantity.String())
		r.text(9, 450, y, formatMinor(cur, l.AmountMinor))
		y += 16
	}
	r.pdf.Line(50, y, 545, y)
	r.text(11, 330, y+10, "Total")
	r.text(11, 450, y+10, formatMinor(cur, inv.TotalMinor))
	r.text(7, 50, y+40, "content_hash (SHA-256 of the canonical JSON): "+inv.ContentHash)

	if r.err != nil {
		return nil, fmt.Errorf("render pdf: %w", r.err)
	}
	return r.pdf.GetBytesPdfReturnErr()
}

// renderer wraps gopdf, keeps the first error, and replaces characters the
// font cannot draw.
type renderer struct {
	pdf  *gopdf.GoPdf
	font *sfnt.Font
	buf  sfnt.Buffer
	err  error
}

func newRenderer() (*renderer, error) {
	f, err := sfnt.Parse(goregular.TTF)
	if err != nil {
		return nil, err
	}
	pdf := &gopdf.GoPdf{}
	pdf.Start(gopdf.Config{PageSize: *gopdf.PageSizeA4})
	pdf.AddPage()
	if err := pdf.AddTTFFontData("go", goregular.TTF); err != nil {
		return nil, err
	}
	return &renderer{pdf: pdf, font: f}, nil
}

func (r *renderer) text(size, x, y float64, s string) {
	if r.err != nil {
		return
	}
	if r.err = r.pdf.SetFont("go", "", size); r.err != nil {
		return
	}
	r.pdf.SetXY(x, y)
	r.err = r.pdf.Cell(nil, r.printable(s))
}

func (r *renderer) color(red, green, blue uint8) { r.pdf.SetTextColor(red, green, blue) }

func (r *renderer) printable(s string) string {
	return strings.Map(func(c rune) rune {
		if i, err := r.font.GlyphIndex(&r.buf, c); err != nil || i == 0 {
			return '?'
		}
		return c
	}, s)
}

// formatMinor writes minor units as a grouped major amount: "USD 14,549.03".
func formatMinor(cur money.Currency, minor int64) string {
	s := cur.MinorToMajor(minor).FloatString(cur.Exponent)
	sign := ""
	if strings.HasPrefix(s, "-") {
		sign, s = "-", s[1:]
	}
	whole, frac, _ := strings.Cut(s, ".")
	var b strings.Builder
	for i, c := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	if frac != "" {
		b.WriteString("." + frac)
	}
	return cur.Code + " " + sign + b.String()
}
