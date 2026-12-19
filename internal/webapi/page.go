package webapi

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"time"
)

// pagePolicy lets the page load scripts, styles, fonts and data from the hub
// only. Log text is untrusted: if a line ever reached the page as HTML, its
// scripts still would not run (ADR 0031).
const pagePolicy = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; font-src 'self'; " +
	"connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// contentTypes names the type of each kind of file the page has. The standard
// library would ask the operating system, whose answers differ by machine.
var contentTypes = map[string]string{
	".css":   "text/css; charset=utf-8",
	".html":  "text/html; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".md":    "text/markdown; charset=utf-8",
	".svg":   "image/svg+xml",
	".txt":   "text/plain; charset=utf-8",
	".woff2": "font/woff2",
}

type pageFile struct {
	body        []byte
	contentType string
	etag        string
}

// pageFiles reads every file of the compiled page, keyed by its URL path. Only
// an exact path finds a file, so there are no folder listings and no way out
// of the page's folder.
func pageFiles(files fs.FS) (map[string]pageFile, error) {
	out := map[string]pageFile{}
	err := fs.WalkDir(files, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		body, err := fs.ReadFile(files, name)
		if err != nil {
			return err
		}
		ct := contentTypes[path.Ext(name)]
		if ct == "" {
			ct = "application/octet-stream"
		}
		out["/"+name] = pageFile{body: body, contentType: ct, etag: fmt.Sprintf(`"%x"`, sha256.Sum256(body))}
		return nil
	})
	if index, ok := out["/index.html"]; ok {
		out["/"] = index
	}
	return out, err
}

// servePage answers with one of the page's files. The browser keeps a copy but
// asks each time whether it is still current (no-cache with an ETag), so a new
// hub version shows at once and the fonts are not sent again.
func (h *handler) servePage(w http.ResponseWriter, r *http.Request, f pageFile) {
	hdr := w.Header()
	hdr.Set("Content-Type", f.contentType)
	hdr.Set("Content-Security-Policy", pagePolicy)
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("Referrer-Policy", "no-referrer")
	hdr.Set("Cache-Control", "no-cache")
	hdr.Set("ETag", f.etag)
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(f.body))
}
