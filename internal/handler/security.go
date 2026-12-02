package handler

import (
	"net"
	"net/http"
	"strings"
)

// agrega encabezados de seguridad a todas las respuestas
func securityHeaders(next http.Handler, https bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff") // el navegador no adivina el tipo de contenido
		h.Set("X-Frame-Options", "DENY") // no se puede incrustar en un iframe
		h.Set("Referrer-Policy", "no-referrer") // no envia la pagina de origen
		h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'") // la API no carga ningun recurso
		h.Set("Cache-Control", "no-store") // no guarda datos personales en cache
		if https { // con https obliga al navegador a usarlo siempre
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(w, r)
	})
}

// detras de Caddy usa la IP real del cliente que viene en X-Forwarded-For
func proxyMiddleware(next http.Handler, trust bool) http.Handler {
	if !trust { // sin proxy no cambia nada
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr) // IP de quien conecta
		if peer := net.ParseIP(host); err == nil && peer != nil && peer.IsLoopback() { // solo se confia si la peticion viene del proxy local
			if fwd := r.Header.Get("X-Forwarded-For"); fwd != "" { // encabezado con la IP original
				parts := strings.Split(fwd, ",") // puede traer varias IP
				if client := net.ParseIP(strings.TrimSpace(parts[len(parts)-1])); client != nil { // la ultima la agrego Caddy y no se puede falsificar
					r.RemoteAddr = net.JoinHostPort(client.String(), "0") // reemplaza la IP para limites y registros
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}
