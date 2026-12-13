package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var (
	nordFG = color.RGBA{0xd8, 0xde, 0xe9, 0xff}
	nordBG = color.RGBA{0x2e, 0x34, 0x40, 0xff}
)

func TestParseHexColour(t *testing.T) {
	for in, want := range map[string]color.RGBA{
		"#d8dee9": nordFG,
		"#D8DEE9": nordFG,
		"#000":    {0, 0, 0, 0xff},
		"#fA0":    {0xff, 0xaa, 0x00, 0xff},
	} {
		if got, ok := parseHexColour(in); !ok || got != want {
			t.Errorf("parseHexColour(%q) = %v, %v; want %v", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "#", "d8dee9", "#d8dee", "#d8dee9ff", "#ggg", "#12345z", "white", "var(--fg)", "#d8dee9 !important"} {
		if got, ok := parseHexColour(in); ok {
			t.Errorf("parseHexColour(%q) = %v, want no colour", in, got)
		}
	}
	if got := hexColour(nordBG); got != "#2e3440" {
		t.Errorf("hexColour = %q", got)
	}
}

func TestQRColours(t *testing.T) {
	cases := []struct {
		name   string
		css    string
		fg, bg color.RGBA
	}{
		{"no theme", "", qrDefaultFG, qrDefaultBG},
		{"no QR variables", ":root { --bg: #2e3440; --fg: #d8dee9 }", qrDefaultFG, qrDefaultBG},
		{"both", ":root {\n  --qr-fg: #d8dee9;\n  --qr-bg: #2e3440;\n}", nordFG, nordBG},
		{"short hex, no final semicolon", ":root{--qr-fg:#fff;--qr-bg:#000}", color.RGBA{0xff, 0xff, 0xff, 0xff}, color.RGBA{0, 0, 0, 0xff}},
		{"only fg", ":root { --qr-fg: #2e3440; }", nordBG, qrDefaultBG},
		{"not plain hex", ":root { --qr-fg: var(--fg); --qr-bg: color-mix(in oklab, #fff, #000 10%); }", qrDefaultFG, qrDefaultBG},
		{"a name", ":root { --qr-fg: navy; --qr-bg: #2e3440; }", qrDefaultFG, nordBG},
		{"last wins", ":root { --qr-fg: #000; }\nhtml { --qr-fg: #d8dee9; }", nordFG, qrDefaultBG},
		{"in a comment", "/* --qr-fg: #fff; */ :root { --qr-bg: #2e3440; /* --qr-bg: #fff; */ }", qrDefaultFG, nordBG},
		{"inside @media", ":root { --qr-fg: #d8dee9; }\n@media (prefers-color-scheme: light) { :root { --qr-fg: #000; --qr-bg: #fff; } }", nordFG, qrDefaultBG},
		{"other properties", ":root { --qr-fg-x: #fff; color: #fff; }", qrDefaultFG, qrDefaultBG},
	}
	for _, c := range cases {
		if fg, bg := qrColours([]byte(c.css)); fg != c.fg || bg != c.bg {
			t.Errorf("%s: got %v on %v, want %v on %v", c.name, fg, bg, c.fg, c.bg)
		}
	}
}

func TestQRStyleFromBranding(t *testing.T) {
	dir := t.TempDir()
	css := ":root {\n  --bg: #2e3440;\n  --qr-fg: #d8dee9;\n  --qr-bg: #2e3440;\n}\n"
	if err := os.WriteFile(filepath.Join(dir, "theme.css"), []byte(css), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := loadBranding(dir, "Screenshare")
	if err != nil {
		t.Fatal(err)
	}
	if st := qrStyleFor(b); st.fg != nordFG || st.bg != nordBG || st.logo != nil {
		t.Errorf("themed style: %+v", st)
	}
	b, _ = loadBranding("", "Screenshare")
	if st := qrStyleFor(b); st.fg != qrDefaultFG || st.bg != qrDefaultBG {
		t.Errorf("unthemed style: %+v", st)
	}
}

func decodePNG(t *testing.T, b []byte) image.Image {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func rgbaAt(img image.Image, x, y int) color.RGBA {
	return color.RGBAModel.Convert(img.At(x, y)).(color.RGBA)
}

func TestQRPNGColours(t *testing.T) {
	const link = "https://screenshare.example.com/#abcdefghjk"
	for _, st := range []qrStyle{{fg: qrDefaultFG, bg: qrDefaultBG}, {fg: nordFG, bg: nordBG}} {
		b, err := qrPNG(link, st)
		if err != nil {
			t.Fatal(err)
		}
		img := decodePNG(t, b)
		side := img.Bounds().Dx()
		q := qrQuietZone * qrModulePx
		// The quiet zone is background; the finder pattern's corner module is drawn.
		for _, p := range []image.Point{{0, 0}, {side - 1, side - 1}, {q - 1, q - 1}, {side - 1, 0}} {
			if got := rgbaAt(img, p.X, p.Y); got != st.bg {
				t.Errorf("%v on %v: quiet zone %v is %v", st.fg, st.bg, p, got)
			}
		}
		if got := rgbaAt(img, q, q); got != st.fg {
			t.Errorf("%v on %v: first module is %v", st.fg, st.bg, got)
		}
		// With no logo, every pixel is one of the two colours, and both are used.
		var nfg, nbg int
		for y := 0; y < side; y++ {
			for x := 0; x < side; x++ {
				switch rgbaAt(img, x, y) {
				case st.fg:
					nfg++
				case st.bg:
					nbg++
				default:
					t.Fatalf("%v on %v: pixel (%d, %d) is %v", st.fg, st.bg, x, y, rgbaAt(img, x, y))
				}
			}
		}
		if nfg == 0 || nbg == 0 {
			t.Errorf("%d module pixels, %d background pixels", nfg, nbg)
		}
	}
}

func TestQRPNGLogo(t *testing.T) {
	red := color.RGBA{0xbf, 0x61, 0x6a, 0xff}
	logo := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for i := range logo.Pix {
		logo.Pix[i] = []byte{red.R, red.G, red.B, red.A}[i%4]
	}
	st := qrStyle{fg: nordFG, bg: nordBG, logo: logo}
	link := "https://screenshare.example.com/#abcdefghjk"
	s, err := encodeQR(link, true)
	if err != nil || s.logoBox == 0 {
		t.Fatalf("no logo square: %v", err)
	}
	b, err := qrPNG(link, st)
	if err != nil {
		t.Fatal(err)
	}
	img := decodePNG(t, b)
	at := (qrQuietZone + s.logoAt) * qrModulePx
	box := s.logoBox * qrModulePx
	// The square's one-module border is background, the middle is the logo.
	if got := rgbaAt(img, at+qrModulePx/2, at+box/2); got != nordBG {
		t.Errorf("logo border is %v", got)
	}
	if got := rgbaAt(img, at+box/2, at+box/2); got != red {
		t.Errorf("logo middle is %v", got)
	}
}

func TestQRSVGFallbacks(t *testing.T) {
	svg, err := qrSVG("https://screenshare.example.com/#abcdefghjk", qrStyle{fg: nordFG, bg: nordBG})
	if err != nil {
		t.Fatal(err)
	}
	if s := string(svg); !strings.Contains(s, `fill="#2e3440"/>`) ||
		!strings.Contains(s, `<path class="qr-fg" fill="#d8dee9"`) {
		t.Errorf("SVG fills: %.300s", s)
	}
	svg, _ = qrSVG("https://screenshare.example.com/#abcdefghjk", qrStyle{fg: qrDefaultFG, bg: qrDefaultBG})
	if s := string(svg); !strings.Contains(s, `fill="#ffffff"/>`) || !strings.Contains(s, `<path class="qr-fg" fill="#000000"`) {
		t.Errorf("default SVG fills: %.300s", s)
	}
}
