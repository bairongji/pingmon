package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"regexp"
	"strings"
	"sync"
)

// ---------- static assets: in memory, pre-gzipped, versioned ----------

type asset struct {
	raw, gz []byte
	etag    string
	ctype   string
}

type staticSite struct {
	files map[string]*asset
}

func gzBytes(b []byte) []byte {
	var buf bytes.Buffer
	w, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	w.Write(b)
	w.Close()
	return buf.Bytes()
}

func newStaticSite(fsys fs.FS) *staticSite {
	s := &staticSite{files: map[string]*asset{}}
	hashes := map[string]string{}
	fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		b, _ := fs.ReadFile(fsys, p)
		h := sha256.Sum256(b)
		hashes[p] = hex.EncodeToString(h[:])[:12]
		ct := mime.TypeByExtension(path.Ext(p))
		if ct == "" {
			ct = "application/octet-stream"
		}
		s.files["/"+p] = &asset{raw: b, etag: `"` + hashes[p] + `"`, ctype: ct}
		return nil
	})
	// index.html: append ?v=hash to local css/js so they can be cached forever
	if idx := s.files["/index.html"]; idx != nil {
		re := regexp.MustCompile(`(href|src)="([a-z0-9_.-]+\.(?:js|css))"`)
		out := re.ReplaceAllStringFunc(string(idx.raw), func(m string) string {
			sm := re.FindStringSubmatch(m)
			if h, ok := hashes[sm[2]]; ok {
				return sm[1] + `="` + sm[2] + `?v=` + h + `"`
			}
			return m
		})
		idx.raw = []byte(out)
		h := sha256.Sum256(idx.raw)
		idx.etag = `"` + hex.EncodeToString(h[:])[:12] + `"`
	}
	for _, a := range s.files {
		if strings.HasPrefix(a.ctype, "text/") || strings.Contains(a.ctype, "javascript") || strings.Contains(a.ctype, "json") || strings.Contains(a.ctype, "svg") {
			a.gz = gzBytes(a.raw)
		}
	}
	return s
}

func (s *staticSite) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	if p == "/" {
		p = "/index.html"
	}
	a := s.files[p]
	if a == nil {
		a = s.files["/index.html"]
		p = "/index.html"
	}
	h := w.Header()
	h.Set("Content-Type", a.ctype)
	h.Set("ETag", a.etag)
	h.Set("Vary", "Accept-Encoding")
	if p != "/index.html" && r.URL.Query().Get("v") != "" {
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		h.Set("Cache-Control", "no-cache")
	}
	if r.Header.Get("If-None-Match") == a.etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	body := a.raw
	if a.gz != nil && strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		h.Set("Content-Encoding", "gzip")
		body = a.gz
	}
	w.Write(body)
}

// ---------- gzip for API JSON (not SSE) ----------

var gzPool = sync.Pool{New: func() any { w, _ := gzip.NewWriterLevel(io.Discard, 5); return w }}

type gzWriter struct {
	http.ResponseWriter
	gz      *gzip.Writer
	started bool
	skip    bool
}

func (g *gzWriter) WriteHeader(code int) {
	if !g.started {
		g.started = true
		h := g.Header()
		if code == http.StatusNoContent || code == http.StatusNotModified || h.Get("Content-Encoding") != "" {
			g.skip = true
		} else {
			h.Del("Content-Length")
			h.Set("Content-Encoding", "gzip")
			h.Add("Vary", "Accept-Encoding")
		}
	}
	g.ResponseWriter.WriteHeader(code)
}

func (g *gzWriter) Write(b []byte) (int, error) {
	if !g.started {
		g.WriteHeader(http.StatusOK)
	}
	if g.skip {
		return g.ResponseWriter.Write(b)
	}
	return g.gz.Write(b)
}

func gzipAPI(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/events" || !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			next.ServeHTTP(w, r)
			return
		}
		gz := gzPool.Get().(*gzip.Writer)
		gz.Reset(w)
		gw := &gzWriter{ResponseWriter: w, gz: gz}
		next.ServeHTTP(gw, r)
		if gw.started && !gw.skip {
			gz.Close()
		}
		gzPool.Put(gz)
	})
}
