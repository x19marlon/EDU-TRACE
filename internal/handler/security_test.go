package handler

import (
	"github.com/marlon/edu-trace/internal/pgdb/pgtest"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"github.com/marlon/edu-trace/internal/auth"
)

func TestSecurityHeaders(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("{}")) })
	for _, https := range []bool{false, true} {
		rec := httptest.NewRecorder()
		securityHeaders(ok, https).ServeHTTP(rec, httptest.NewRequest("GET", "/api/health", nil))
		h := rec.Header()
		if h.Get("X-Content-Type-Options") != "nosniff" || h.Get("X-Frame-Options") != "DENY" ||
			h.Get("Cache-Control") != "no-store" || h.Get("Content-Security-Policy") == "" {
			t.Fatalf("cabeceras: %v", h)
		}
		if (h.Get("Strict-Transport-Security") != "") != https {
			t.Fatalf("HSTS solo con HTTPS (https=%v): %v", https, h)
		}
	}
}

func TestProxyMiddleware(t *testing.T) {
	var seen string
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { seen = clientIP(r) })
	local, err := ParseTrustedProxies("") // por defecto solo el proxy de la misma maquina
	if err != nil {
		t.Fatal(err)
	}
	pods, err := ParseTrustedProxies("10.42.0.0/16, 127.0.0.1/32") // la red de pods de Kubernetes
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		trusted []netip.Prefix
		remote, fwd, want string
	}{
		{local, "127.0.0.1:5000", "6.6.6.6, 200.1.2.3", "200.1.2.3"},
		{local, "[::1]:5000", "200.1.2.3", "200.1.2.3"},
		{local, "10.0.0.9:5000", "200.1.2.3", "10.0.0.9"},
		{local, "127.0.0.1:5000", "basura", "127.0.0.1"},
		{nil, "127.0.0.1:5000", "200.1.2.3", "127.0.0.1"},
		{pods, "10.42.3.7:5000", "6.6.6.6, 200.1.2.3", "200.1.2.3"}, // Traefik en otro pod
		{pods, "10.43.0.1:5000", "200.1.2.3", "10.43.0.1"}, // fuera de la red de confianza
		{pods, "[::1]:5000", "200.1.2.3", "::1"}, // ::1 no esta en la lista
	}
	for _, c := range cases {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.remote
		r.Header.Set("X-Forwarded-For", c.fwd)
		proxyMiddleware(next, c.trusted).ServeHTTP(httptest.NewRecorder(), r)
		if seen != c.want {
			t.Errorf("%+v: IP %q", c, seen)
		}
	}
}

func TestParseTrustedProxies(t *testing.T) {
	for _, bad := range []string{"basura", "10.42.0.0/99", "10.42.0.0/16,,"} {
		if _, err := ParseTrustedProxies(bad); err == nil {
			t.Errorf("%q deberia dar error", bad)
		}
	}
}

func TestAIRequestLimit(t *testing.T) {
	store, err := auth.OpenStore(pgtest.NewDB(t), t.TempDir(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	student, err := store.CreateUser("Ana", "ana@u.edu", "password123", auth.RoleStudent)
	if err != nil {
		t.Fatal(err)
	}
	limit := store.NewLimiter("ia_hora", 2, time.Hour)
	for i := 0; i < 2; i++ {
		if !aiAllowed(httptest.NewRecorder(), store, limit, student, "") {
			t.Fatalf("pedido %d rechazado", i+1)
		}
	}
	rec := httptest.NewRecorder()
	if aiAllowed(rec, store, limit, student, "") {
		t.Fatal("el tercer pedido de la hora debía rechazarse")
	}
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("respuesta: %d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	teacher, err := store.CreateUser("Elena", "elena@u.edu", "password123", auth.RoleTeacher)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if !aiAllowed(httptest.NewRecorder(), store, limit, teacher, "") {
			t.Fatal("el límite es solo para estudiantes")
		}
	}
	monitor, err := store.CreateUser("Mona", "mona@u.edu", "password123", auth.RoleMonitor)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if !aiAllowed(httptest.NewRecorder(), store, limit, monitor, "") {
			t.Fatalf("pedido %d del monitor rechazado", i+1)
		}
	}
	if aiAllowed(httptest.NewRecorder(), store, limit, monitor, "") {
		t.Fatal("el monitor tiene el mismo límite que un estudiante")
	}
}
