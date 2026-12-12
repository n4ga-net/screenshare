package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
)

// Branding is optional site-specific look, provided at run time (e.g. from
// a Kubernetes ConfigMap) so the image stays generic. SCREENSHARE_BRANDING_DIR
// may hold any of these files; anything else in it is ignored:
//
//	logo.png              shown above the page title
//	favicon.png           browser tab icon
//	apple-touch-icon.png  home-screen icon
//	theme.css             loaded after the built-in styles; override the
//	                      CSS variables there (see web/public/app.css)
//
// They're read once at start and served under /branding/ on both ports.
// The pages' Content-Security-Policy still applies, so theme.css can't pull
// anything from other origins.
type Branding struct {
	SiteName string
	files    map[string]brandFile
}

type brandFile struct {
	data  []byte
	ctype string
}

var brandingFiles = map[string]string{
	"logo.png":             "image/png",
	"favicon.png":          "image/png",
	"apple-touch-icon.png": "image/png",
	"theme.css":            "text/css; charset=utf-8",
}

const maxBrandingFile = 1 * mib

var pngMagic = []byte("\x89PNG\r\n\x1a\n")

func loadBranding(dir, siteName string) (*Branding, error) {
	b := &Branding{SiteName: siteName, files: map[string]brandFile{}}
	if dir == "" {
		return b, nil
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("SCREENSHARE_BRANDING_DIR %q is not a directory", dir)
	}
	for name, ctype := range brandingFiles {
		data, err := readCapped(filepath.Join(dir, name), maxBrandingFile)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("branding %s: %w", name, err)
		}
		if ctype == "image/png" && !bytes.HasPrefix(data, pngMagic) {
			return nil, fmt.Errorf("branding %s is not a PNG", name)
		}
		b.files[name] = brandFile{data: data, ctype: ctype}
	}
	return b, nil
}

func readCapped(path string, max int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > max {
		return nil, fmt.Errorf("larger than %d bytes", max)
	}
	return data, nil
}

// Has reports whether a branding file was provided; templates use it.
func (b *Branding) Has(name string) bool {
	_, ok := b.files[name]
	return ok
}

// Names lists the provided files, for the start-up log.
func (b *Branding) Names() []string {
	names := make([]string, 0, len(b.files))
	for n := range b.files {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

func (b *Branding) register(mux *http.ServeMux) {
	for name, f := range b.files {
		mux.HandleFunc("GET /branding/"+name, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", f.ctype)
			w.Write(f.data)
		})
	}
}
