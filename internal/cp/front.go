package cp

import (
	"errors"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// NewFront serves the built front from fsys as a single-page app: an
// existing file is served as is, every other path gets index.html. A nil
// fsys or one without index.html answers 404 with a hint.
func NewFront(fsys fs.FS) http.Handler {
	return &front{fsys: fsys}
}

type front struct {
	fsys fs.FS
}

func (f *front) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if f.fsys == nil {
		http.Error(w, "front not built: run make build", http.StatusNotFound)
		return
	}
	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if name != "" && name != "index.html" {
		if st, err := fs.Stat(f.fsys, name); err == nil && !st.IsDir() {
			if strings.HasPrefix(name, "assets/") {
				// Vite puts content hashes in asset names
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			}
			http.ServeFileFS(w, r, f.fsys, name)
			return
		}
		if strings.HasPrefix(name, "assets/") {
			http.NotFound(w, r)
			return
		}
	}
	index, err := fs.ReadFile(f.fsys, "index.html")
	if errors.Is(err, fs.ErrNotExist) {
		http.Error(w, "front not built: run make build", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(index)
}
