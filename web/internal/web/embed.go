// Package web bundles the static Floor view (HTML/CSS/JS) into the binary via go:embed and
// serves it CWD-independently. Keeping the assets embedded means the server can be launched
// from any directory and still serve the UI from a single binary.
package web

import (
	"bytes"
	"embed"
	"fmt"
	"html"
	"io/fs"
	"net/http"
	"time"
)

//go:embed static
var staticFiles embed.FS

// Static returns the embedded static/ tree as a file system.
func Static() fs.FS {
	sub, err := fs.Sub(staticFiles, "static")
	if err != nil {
		// staticFiles is embedded at build time; this can only fail on a programming error.
		panic(err)
	}
	return sub
}

const buildMetaPlaceholder = `<meta name="af-build" content="">`

// Handler serves the embedded Floor view (index.html, styles, app.js, assets) over HTTP. The shell
// document at / carries build in its af-build meta, because a page cannot read the headers of its
// own document and must know which build served it.
func Handler(build string) http.Handler {
	files := http.FileServerFS(Static())
	shell := shellDocument(build)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(shell))
			return
		}
		files.ServeHTTP(w, r)
	})
}

func shellDocument(build string) []byte {
	doc, err := fs.ReadFile(Static(), "index.html")
	if err != nil {
		panic(err)
	}
	if n := bytes.Count(doc, []byte(buildMetaPlaceholder)); n != 1 {
		panic(fmt.Sprintf("index.html carries %d %s placeholders, want exactly 1", n, buildMetaPlaceholder))
	}
	meta := `<meta name="af-build" content="` + html.EscapeString(build) + `">`
	return bytes.Replace(doc, []byte(buildMetaPlaceholder), []byte(meta), 1)
}
