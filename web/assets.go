package web

import (
	"bytes"
	"embed"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// rawAssets embeds the production Svelte build output from web/frontend/dist.
// Only web/frontend/dist/.gitkeep is tracked in git so core Go builds and tests
// succeed without Node.js; running `npm --prefix web/frontend run build` before
// building cmd/seki embeds the full SPA.
//
//go:embed all:frontend/dist
var rawAssets embed.FS

// webError is a constant sentinel error type compatible with gochecknoglobals.
type webError string

func (e webError) Error() string { return string(e) }

// ErrAssetsNotBuilt reports that seki was compiled without Svelte frontend build output.
const ErrAssetsNotBuilt webError = "seki frontend assets are not built: run 'npm --prefix web/frontend ci && npm --prefix web/frontend run build' and rebuild cmd/seki"

const (
	spaIndexFile          = "index.html"
	immutableAssetPrefix  = "assets/"
	immutableCacheControl = "public, max-age=31536000, immutable"
	noCacheControl        = "no-cache"
	maxEmbeddedAssetBytes = 32 << 20 // 32 MiB cap for non-ReadSeeker fs.FS fallback
)

// Assets returns the embedded frontend assets rooted at frontend/dist.
func Assets() fs.FS {
	sub, err := fs.Sub(rawAssets, "frontend/dist")
	if err != nil {
		return rawAssets
	}
	return sub
}

// AssetsBuilt reports whether production Svelte frontend output (index.html)
// was embedded into this binary.
func AssetsBuilt() bool {
	return assetsBuiltIn(Assets())
}

func assetsBuiltIn(assets fs.FS) bool {
	if assets == nil {
		return false
	}
	info, err := fs.Stat(assets, spaIndexFile)
	return err == nil && info != nil && !info.IsDir()
}

// NewSPAHandler returns an [http.Handler] serving static assets from assets
// with SPA fallback to index.html for client-side routes.
//
// Security and caching invariants:
//   - Only GET and HEAD methods are permitted (405 Method Not Allowed otherwise).
//   - Paths under /api/ or /auth/ never fall back to index.html (always 404).
//   - Dotfiles (e.g. .gitkeep), backslashes, NUL bytes, and traversal segments are rejected.
//   - Content-hashed /assets/* files receive immutable 1-year Cache-Control;
//     all other files and index.html receive Cache-Control: no-cache.
//   - When index.html is absent (unbuilt checkout), responds 503 Service Unavailable.
func NewSPAHandler(assets fs.FS) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if isReservedPrefix(r.URL.Path) {
			http.NotFound(w, r)
			return
		}
		if !assetsBuiltIn(assets) {
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, ErrAssetsNotBuilt.Error(), http.StatusServiceUnavailable)
			return
		}
		rel, ok := sanitizeAssetPath(r.URL.Path)
		if !ok {
			http.NotFound(w, r)
			return
		}
		if rel != "" && serveStaticAsset(w, r, assets, rel) {
			return
		}
		serveStaticAsset(w, r, assets, spaIndexFile)
	})
}

func isReservedPrefix(urlPath string) bool {
	return urlPath == "/api" || strings.HasPrefix(urlPath, "/api/") ||
		urlPath == "/auth" || strings.HasPrefix(urlPath, "/auth/")
}

func sanitizeAssetPath(urlPath string) (string, bool) {
	if strings.ContainsAny(urlPath, "\\\x00") {
		return "", false
	}
	cleaned := strings.TrimPrefix(path.Clean("/"+urlPath), "/")
	if cleaned == "" || cleaned == "." {
		return "", true
	}
	for seg := range strings.SplitSeq(cleaned, "/") {
		if seg == "" || seg == ".." || strings.HasPrefix(seg, ".") {
			return "", false
		}
	}
	return cleaned, true
}

func serveStaticAsset(w http.ResponseWriter, r *http.Request, assets fs.FS, rel string) bool {
	f, err := assets.Open(rel)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil || info.IsDir() {
		return false
	}

	if strings.HasPrefix(rel, immutableAssetPrefix) {
		w.Header().Set("Cache-Control", immutableCacheControl)
	} else {
		w.Header().Set("Cache-Control", noCacheControl)
	}

	modTime := info.ModTime()
	if rs, ok := f.(io.ReadSeeker); ok {
		http.ServeContent(w, r, info.Name(), modTime, rs)
		return true
	}
	data, err := io.ReadAll(io.LimitReader(f, maxEmbeddedAssetBytes+1))
	if err != nil {
		http.Error(w, "failed reading embedded asset", http.StatusInternalServerError)
		return true
	}
	if len(data) > maxEmbeddedAssetBytes {
		http.Error(w, "embedded asset exceeds size limit", http.StatusInternalServerError)
		return true
	}
	http.ServeContent(w, r, info.Name(), modTime, bytes.NewReader(data))
	return true
}
