package server

import (
	"bufio"
	"compress/gzip"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

var gzipWriterPool = sync.Pool{
	New: func() any {
		w, _ := gzip.NewWriterLevel(io.Discard, gzip.DefaultCompression)
		return w
	},
}

func acquireGzipWriter(dst io.Writer) *gzip.Writer {
	w := gzipWriterPool.Get().(*gzip.Writer)
	w.Reset(dst)
	return w
}

func releaseGzipWriter(w *gzip.Writer) {
	if w == nil {
		return
	}
	w.Reset(io.Discard)
	gzipWriterPool.Put(w)
}

func gzipMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead ||
			isWebSocketRequest(r) ||
			r.Header.Get("Range") != "" ||
			isUncompressedPath(r.URL.Path) ||
			!acceptsGzip(r) {
			next.ServeHTTP(w, r)
			return
		}
		gw := &gzipResponseWriter{rw: w}
		defer gw.Close()
		next.ServeHTTP(gw, r)
	})
}

func isWebSocketRequest(r *http.Request) bool {
	if r.URL.Path == "/ws" || r.URL.Path == "/ws/chat" {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") {
		return true
	}
	return headerHasToken(r.Header.Values("Connection"), "upgrade")
}

func isUncompressedPath(path string) bool {
	return strings.Contains(path, "/uploads/") ||
		strings.HasSuffix(path, "/files/raw") ||
		strings.HasSuffix(path, "/download")
}

func headerHasToken(values []string, target string) bool {
	for _, value := range values {
		for part := range strings.SplitSeq(value, ",") {
			if strings.EqualFold(strings.TrimSpace(part), target) {
				return true
			}
		}
	}
	return false
}

func acceptsGzip(r *http.Request) bool {
	for _, value := range r.Header.Values("Accept-Encoding") {
		for part := range strings.SplitSeq(value, ",") {
			item := strings.TrimSpace(part)
			if item == "" {
				continue
			}
			encoding, params, hasParams := strings.Cut(item, ";")
			if !strings.EqualFold(strings.TrimSpace(encoding), "gzip") {
				continue
			}
			if !hasParams {
				return true
			}
			allowed := true
			for param := range strings.SplitSeq(params, ";") {
				k, v, ok := strings.Cut(strings.TrimSpace(param), "=")
				if !ok || !strings.EqualFold(strings.TrimSpace(k), "q") {
					continue
				}
				q, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
				if err != nil || q <= 0 {
					allowed = false
				}
			}
			if allowed {
				return true
			}
		}
	}
	return false
}

func isCompressibleContentType(contentType string) bool {
	if contentType == "" {
		return false
	}
	mt, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		mt, _, _ = strings.Cut(contentType, ";")
		mt = strings.ToLower(strings.TrimSpace(mt))
	}
	if mt == "text/event-stream" {
		return false
	}
	if strings.HasPrefix(mt, "text/") {
		return true
	}
	switch mt {
	case "application/json", "application/javascript", "application/x-javascript",
		"application/manifest+json", "image/svg+xml":
		return true
	}
	return strings.HasSuffix(mt, "+json")
}

func isAttachmentDisposition(disposition string) bool {
	if disposition == "" {
		return false
	}
	media, _, err := mime.ParseMediaType(disposition)
	if err != nil {
		media, _, _ = strings.Cut(disposition, ";")
		media = strings.ToLower(strings.TrimSpace(media))
	}
	return media == "attachment"
}

func appendVary(h http.Header, token string) {
	if headerHasToken(h.Values("Vary"), token) {
		return
	}
	if existing := h.Get("Vary"); existing != "" {
		h.Set("Vary", existing+", "+token)
		return
	}
	h.Set("Vary", token)
}

func statusAllowsCompression(code int) bool {
	return code >= 200 &&
		code != http.StatusNoContent &&
		code != http.StatusNotModified &&
		code != http.StatusPartialContent
}

// gzipResponseWriter wraps http.ResponseWriter without embedding it so
// io.ReaderFrom (used by http.ServeContent) cannot bypass gzip compression.
type gzipResponseWriter struct {
	rw          http.ResponseWriter
	gz          *gzip.Writer
	wroteHeader bool
	compress    bool
	hijacked    bool
}

func (gw *gzipResponseWriter) Header() http.Header {
	return gw.rw.Header()
}

func (gw *gzipResponseWriter) WriteHeader(code int) {
	if gw.wroteHeader {
		return
	}
	gw.wroteHeader = true
	h := gw.rw.Header()
	if statusAllowsCompression(code) &&
		h.Get("Content-Encoding") == "" &&
		!isAttachmentDisposition(h.Get("Content-Disposition")) &&
		isCompressibleContentType(h.Get("Content-Type")) {
		gw.compress = true
		h.Del("Content-Length")
		h.Del("Accept-Ranges")
		h.Set("Content-Encoding", "gzip")
		appendVary(h, "Accept-Encoding")
		if etag := h.Get("ETag"); etag != "" && !strings.HasPrefix(etag, "W/") {
			h.Set("ETag", "W/"+etag)
		}
	}
	gw.rw.WriteHeader(code)
}

func (gw *gzipResponseWriter) Write(p []byte) (int, error) {
	if !gw.wroteHeader {
		if gw.rw.Header().Get("Content-Type") == "" {
			gw.rw.Header().Set("Content-Type", http.DetectContentType(p))
		}
		gw.WriteHeader(http.StatusOK)
	}
	if !gw.compress {
		return gw.rw.Write(p)
	}
	if gw.gz == nil {
		gw.gz = acquireGzipWriter(gw.rw)
	}
	return gw.gz.Write(p)
}

func (gw *gzipResponseWriter) Flush() {
	if gw.gz != nil {
		_ = gw.gz.Flush()
	}
	if flusher, ok := gw.rw.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (gw *gzipResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := gw.rw.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("http.Hijacker is not supported")
	}
	conn, rw, err := hijacker.Hijack()
	if err == nil {
		gw.hijacked = true
		gw.compress = false
	}
	return conn, rw, err
}

func (gw *gzipResponseWriter) Unwrap() http.ResponseWriter {
	return gw.rw
}

func (gw *gzipResponseWriter) Close() {
	if gw.hijacked || !gw.compress {
		return
	}
	if gw.gz == nil {
		gw.gz = acquireGzipWriter(gw.rw)
	}
	_ = gw.gz.Close()
	releaseGzipWriter(gw.gz)
	gw.gz = nil
}
