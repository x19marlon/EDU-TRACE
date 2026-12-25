package handler

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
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

// redes desde las que se acepta X-Forwarded-For si TRUSTED_PROXIES esta vacio: Caddy en la misma maquina
const defaultTrustedProxies = "127.0.0.0/8,::1/128"

// lee TRUSTED_PROXIES, redes separadas por coma (en Kubernetes la red de pods, porque Traefik es otro pod)
func ParseTrustedProxies(list string) ([]netip.Prefix, error) {
	if strings.TrimSpace(list) == "" { // sin valor solo el proxy local
		list = defaultTrustedProxies
	}
	var out []netip.Prefix
	for _, part := range strings.Split(list, ",") {
		p, err := netip.ParsePrefix(strings.TrimSpace(part)) // red con mascara, por ejemplo 10.42.0.0/16
		if err != nil {
			return nil, fmt.Errorf("TRUSTED_PROXIES: %q no es una red valida: %w", part, err)
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

// detras de un proxy (Caddy o Traefik) usa la IP real del cliente que viene en X-Forwarded-For
func proxyMiddleware(next http.Handler, trusted []netip.Prefix) http.Handler {
	if len(trusted) == 0 { // sin proxy no cambia nada
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr) // IP de quien conecta
		if peer, perr := netip.ParseAddr(host); err == nil && perr == nil && inPrefixes(peer.Unmap(), trusted) { // solo se confia si la peticion viene del proxy
			if fwd := r.Header.Get("X-Forwarded-For"); fwd != "" { // encabezado con la IP original
				parts := strings.Split(fwd, ",") // puede traer varias IP
				if client := net.ParseIP(strings.TrimSpace(parts[len(parts)-1])); client != nil { // la ultima la agrego el proxy y no se puede falsificar
					r.RemoteAddr = net.JoinHostPort(client.String(), "0") // reemplaza la IP para limites y registros
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// dice si la IP esta en alguna de las redes
func inPrefixes(ip netip.Addr, nets []netip.Prefix) bool {
	for _, n := range nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}
