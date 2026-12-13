package main

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"html/template"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"regexp"
	"strings"

	"rsc.io/qr"
)

// A QR code of a code's direct link, shown once on the "code created" page.
// It uses the highest error correction (H, about 30% of the symbol can be
// lost), so the site's icon can sit in the middle: the icon covers far less
// than that. The PNG is embedded in the page as a data: URL, so the code
// never travels in a URL of its own.

const (
	qrModulePx  = 10 // pixels per module
	qrQuietZone = 4  // modules of background around the symbol, as the spec asks
	// The icon (with its white border) takes at most this share of the
	// symbol's width; 0.22 covers under 5% of the modules.
	qrLogoShare = 0.22
)

// qrStyle is how QR codes look: the colours from the theme and the icon in
// the middle.
type qrStyle struct {
	fg, bg color.RGBA  // modules, and the background and quiet zone
	logo   image.Image // nil for a plain code
}

// Black on white, for a theme that sets no plain hex --qr-fg or --qr-bg.
var (
	qrDefaultFG = color.RGBA{0, 0, 0, 0xff}
	qrDefaultBG = color.RGBA{0xff, 0xff, 0xff, 0xff}
)

func qrStyleFor(b *Branding) qrStyle {
	fg, bg := qrColours(b.files["theme.css"].data)
	return qrStyle{fg: fg, bg: bg, logo: qrLogo(b)}
}

// qrColours reads --qr-fg and --qr-bg from theme.css, so one theme setting
// colours both the page's inline SVG (through admin.css) and the PNG
// download. Only plain hex colours (#rgb or #rrggbb) count: a var(), a
// color-mix() or a name would need a browser to resolve, and such a value
// leaves that colour black (fg) or white (bg). Declarations inside @media
// and other nested blocks are skipped, so a dark-mode override doesn't
// colour the download; of the rest, the last one wins, as in CSS.
func qrColours(css []byte) (fg, bg color.RGBA) {
	fg, bg = qrDefaultFG, qrDefaultBG
	if v, ok := topLevelVar(css, "--qr-fg"); ok {
		if c, ok := parseHexColour(v); ok {
			fg = c
		}
	}
	if v, ok := topLevelVar(css, "--qr-bg"); ok {
		if c, ok := parseHexColour(v); ok {
			bg = c
		}
	}
	return fg, bg
}

var cssComment = regexp.MustCompile(`(?s)/\*.*?\*/`)

// topLevelVar finds the last declaration of a custom property in a rule at
// the top level of a stylesheet (one brace deep), and returns its value.
func topLevelVar(css []byte, name string) (string, bool) {
	src := cssComment.ReplaceAllString(string(css), " ")
	var val string
	var found bool
	depth, start := 0, 0
	for i := 0; i < len(src); i++ {
		switch src[i] {
		case '{':
			depth++
			start = i + 1
		case '}':
			if depth == 1 {
				val, found = lastDecl(src[start:i], name, val, found)
			}
			depth = max(0, depth-1)
			start = i + 1
		case ';':
			if depth == 1 {
				val, found = lastDecl(src[start:i], name, val, found)
				start = i + 1
			}
		}
	}
	return val, found
}

func lastDecl(decl, name, val string, found bool) (string, bool) {
	prop, v, ok := strings.Cut(decl, ":")
	if !ok || strings.TrimSpace(prop) != name {
		return val, found
	}
	return strings.TrimSpace(v), true
}

// parseHexColour reads #rgb or #rrggbb (either case) as an opaque colour.
func parseHexColour(s string) (color.RGBA, bool) {
	if len(s) != 4 && len(s) != 7 || s[0] != '#' {
		return color.RGBA{}, false
	}
	h := s[1:]
	if len(h) == 3 {
		h = string([]byte{h[0], h[0], h[1], h[1], h[2], h[2]})
	}
	b, err := hex.DecodeString(h)
	if err != nil {
		return color.RGBA{}, false
	}
	return color.RGBA{b[0], b[1], b[2], 0xff}, true
}

// hexColour writes c as #rrggbb, for the SVG's fill attributes.
func hexColour(c color.RGBA) string {
	return fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B)
}

// qrLogo picks the icon for the middle of QR codes: the square home-screen
// icon if there is one, else the logo. Nil means a plain QR code.
func qrLogo(b *Branding) image.Image {
	for _, name := range []string{"apple-touch-icon.png", "logo.png"} {
		f, ok := b.files[name]
		if !ok {
			continue
		}
		cfg, err := png.DecodeConfig(bytes.NewReader(f.data))
		if err != nil || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > 4096 || cfg.Height > 4096 {
			continue
		}
		if img, err := png.Decode(bytes.NewReader(f.data)); err == nil {
			return img
		}
	}
	return nil
}

// qrSymbol is an encoded link and, if there's a logo, the square of
// modules cleared for it.
type qrSymbol struct {
	code    *qr.Code
	logoAt  int // first module of the logo square (both axes), without the quiet zone
	logoBox int // its side in modules, including the one-module border; 0 for none
}

func encodeQR(text string, withLogo bool) (*qrSymbol, error) {
	code, err := qr.Encode(text, qr.H)
	if err != nil {
		return nil, err
	}
	s := &qrSymbol{code: code}
	n := code.Size
	// From version 7 (45 modules) an alignment pattern sits in the very
	// middle, and covering it stops scanners reading the code. Links that
	// long (over 58 characters) get a plain code.
	if withLogo && n < 45 {
		box := int(float64(n) * qrLogoShare)
		if (n-box)%2 != 0 {
			box-- // keep it centred on the module grid
		}
		if box >= 5 {
			s.logoAt, s.logoBox = (n-box)/2, box
		}
	}
	return s, nil
}

// dark reports whether module (x, y) is drawn: set, and not under the logo.
func (s *qrSymbol) dark(x, y int) bool {
	if s.logoBox > 0 && x >= s.logoAt && x < s.logoAt+s.logoBox && y >= s.logoAt && y < s.logoAt+s.logoBox {
		return false
	}
	return s.code.Black(x, y)
}

// qrPNG draws text as a QR code PNG in the style's colours (black on white
// unless the theme sets plain hex --qr-fg and --qr-bg), with the logo (if
// any) in the middle. This is the download.
func qrPNG(text string, st qrStyle) ([]byte, error) {
	logo := st.logo
	s, err := encodeQR(text, logo != nil)
	if err != nil {
		return nil, err
	}
	n := s.code.Size
	side := (n + 2*qrQuietZone) * qrModulePx
	img := image.NewRGBA(image.Rect(0, 0, side, side))
	fg, bg := image.NewUniform(st.fg), image.NewUniform(st.bg)
	draw.Draw(img, img.Bounds(), bg, image.Point{}, draw.Src)
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			if s.dark(x, y) {
				draw.Draw(img, moduleRect(x+qrQuietZone, y+qrQuietZone, 1), fg, image.Point{}, draw.Src)
			}
		}
	}
	if s.logoBox > 0 {
		inner := moduleRect(qrQuietZone+s.logoAt+1, qrQuietZone+s.logoAt+1, s.logoBox-2)
		scaled := fitImage(logo, inner.Dx(), inner.Dy())
		off := image.Pt((inner.Dx()-scaled.Bounds().Dx())/2, (inner.Dy()-scaled.Bounds().Dy())/2)
		draw.Draw(img, scaled.Bounds().Add(inner.Min).Add(off), scaled, image.Point{}, draw.Over)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// qrSVG draws text as an inline SVG QR code for the page. admin.css fills
// its classes from the theme's variables (--qr-fg, --qr-bg), so it follows
// theme.css and dark mode; the fill attributes are only fallbacks, the
// PNG's colours. One unit is one module.
func qrSVG(text string, st qrStyle) (template.HTML, error) {
	logo := st.logo
	s, err := encodeQR(text, logo != nil)
	if err != nil {
		return "", err
	}
	n := s.code.Size
	side := n + 2*qrQuietZone
	var b strings.Builder
	fmt.Fprintf(&b, `<svg class="qr-code" xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" role="img" aria-label="QR code for the direct link">`, side, side)
	fmt.Fprintf(&b, `<rect class="qr-bg" width="%d" height="%d" fill="%s"/>`, side, side, hexColour(st.bg))
	// One path for all modules, a rectangle per horizontal run.
	fmt.Fprintf(&b, `<path class="qr-fg" fill="%s" shape-rendering="crispEdges" d="`, hexColour(st.fg))
	for y := 0; y < n; y++ {
		for x := 0; x < n; {
			if !s.dark(x, y) {
				x++
				continue
			}
			run := 1
			for x+run < n && s.dark(x+run, y) {
				run++
			}
			fmt.Fprintf(&b, "M%d %dh%dv1h-%dz", x+qrQuietZone, y+qrQuietZone, run, run)
			x += run
		}
	}
	b.WriteString(`"/>`)
	if s.logoBox > 0 {
		// The logo is scaled to the size it's drawn at in the PNG, which is
		// plenty for a 300px image, and embedded as a data: URL.
		inner := s.logoBox - 2
		scaled := fitImage(logo, inner*qrModulePx, inner*qrModulePx)
		var buf bytes.Buffer
		if err := png.Encode(&buf, scaled); err != nil {
			return "", err
		}
		at := qrQuietZone + s.logoAt + 1
		fmt.Fprintf(&b, `<image x="%d" y="%d" width="%d" height="%d" href="data:image/png;base64,%s"/>`,
			at, at, inner, inner, base64.StdEncoding.EncodeToString(buf.Bytes()))
	}
	b.WriteString(`</svg>`)
	// Safe as HTML: everything in it is numbers, hex colours and base64 made here.
	return template.HTML(b.String()), nil
}

// moduleRect is the pixel square of size×size modules from module (x, y).
func moduleRect(x, y, size int) image.Rectangle {
	return image.Rect(x*qrModulePx, y*qrModulePx, (x+size)*qrModulePx, (y+size)*qrModulePx)
}

// fitImage scales src down (or up) to fit w×h, keeping its shape. Each
// output pixel averages the source pixels it covers, which keeps a
// downscaled icon smooth; the standard library has no scaler.
func fitImage(src image.Image, w, h int) image.Image {
	sb := src.Bounds()
	scale := min(float64(w)/float64(sb.Dx()), float64(h)/float64(sb.Dy()))
	dw, dh := max(1, int(float64(sb.Dx())*scale)), max(1, int(float64(sb.Dy())*scale))
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < dh; y++ {
		y0 := sb.Min.Y + y*sb.Dy()/dh
		y1 := max(y0+1, sb.Min.Y+(y+1)*sb.Dy()/dh)
		for x := 0; x < dw; x++ {
			x0 := sb.Min.X + x*sb.Dx()/dw
			x1 := max(x0+1, sb.Min.X+(x+1)*sb.Dx()/dw)
			var r, g, b, a, cnt uint64
			for sy := y0; sy < y1; sy++ {
				for sx := x0; sx < x1; sx++ {
					pr, pg, pb, pa := src.At(sx, sy).RGBA() // premultiplied
					r, g, b, a, cnt = r+uint64(pr), g+uint64(pg), b+uint64(pb), a+uint64(pa), cnt+1
				}
			}
			dst.Set(x, y, color.RGBA64{uint16(r / cnt), uint16(g / cnt), uint16(b / cnt), uint16(a / cnt)})
		}
	}
	return dst
}

// qrImages is a link's QR code for the "code created" page: an inline SVG
// to show, and a PNG as a data: URL to download. html/template only lets a
// data: URL through as template.URL; this one is built here from bytes we
// made, so that's safe.
type qrImages struct {
	SVG template.HTML
	PNG template.URL
}

func makeQRImages(text string, st qrStyle) (*qrImages, error) {
	svg, err := qrSVG(text, st)
	if err != nil {
		return nil, fmt.Errorf("making QR code: %w", err)
	}
	b, err := qrPNG(text, st)
	if err != nil {
		return nil, fmt.Errorf("making QR code: %w", err)
	}
	return &qrImages{SVG: svg, PNG: template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(b))}, nil
}
