package handler

import (
	"compress/gzip"
	"net/http"
	"strings"
	"sync"
)

var gzipPool = sync.Pool{New: func() any { return gzip.NewWriter(nil) }} // reutiliza los compresores para no crear uno por peticion

// envoltura de la respuesta que comprime con gzip si conviene
type gzipWriter struct {
	http.ResponseWriter // respuesta original
	gz *gzip.Writer // compresor, nil si no se comprime
	decided bool // ya se decidio si comprimir
}

// solo se comprimen JSON y CSV
func compressible(contentType string) bool {
	return strings.HasPrefix(contentType, "application/json") || strings.HasPrefix(contentType, "text/csv")
}

// decide si comprimir segun el tipo de contenido, una sola vez
func (g *gzipWriter) decide() {
	if g.decided { // ya se decidio
		return
	}
	g.decided = true
	h := g.Header()
	if !compressible(h.Get("Content-Type")) || h.Get("Content-Encoding") != "" { // no se comprime
		return
	}
	h.Del("Content-Length") // el largo cambia al comprimir
	h.Set("Content-Encoding", "gzip") // avisa al navegador
	h.Add("Vary", "Accept-Encoding") // las caches distinguen comprimido y sin comprimir
	g.gz = gzipPool.Get().(*gzip.Writer) // toma un compresor del pool
	g.gz.Reset(g.ResponseWriter) // lo apunta a esta respuesta
}

// decide antes de enviar el codigo HTTP
func (g *gzipWriter) WriteHeader(status int) {
	if status != http.StatusNoContent && status != http.StatusNotModified { // esas respuestas no tienen cuerpo
		g.decide()
	}
	g.decided = true
	g.ResponseWriter.WriteHeader(status)
}

// escribe comprimiendo si corresponde
func (g *gzipWriter) Write(b []byte) (int, error) {
	g.decide()
	if g.gz != nil { // comprimiendo
		return g.gz.Write(b)
	}
	return g.ResponseWriter.Write(b)
}

// envia lo pendiente, necesario para el streaming de la IA
func (g *gzipWriter) Flush() {
	if g.gz != nil { // vacia el compresor
		g.gz.Flush()
	}
	if f, ok := g.ResponseWriter.(http.Flusher); ok { // vacia la respuesta original
		f.Flush()
	}
}

// cierra el compresor y lo devuelve al pool
func (g *gzipWriter) close() {
	if g.gz != nil {
		g.gz.Close()
		gzipPool.Put(g.gz)
	}
}

// comprime las respuestas si el navegador acepta gzip
func compressMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead || !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") { // sin soporte de gzip pasa directo
			next.ServeHTTP(w, r)
			return
		}
		gw := &gzipWriter{ResponseWriter: w} // envuelve la respuesta
		defer gw.close() // cierra al terminar
		next.ServeHTTP(gw, r)
	})
}
