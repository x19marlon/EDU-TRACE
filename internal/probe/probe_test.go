package probe

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// responde la sonda pedida con el estado dado
func get(t *testing.T, h http.Handler, path string) int {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	return rec.Code
}

func TestProbes(t *testing.T) {
	var dbErr error
	p := New(func(ctx context.Context) error { return dbErr })
	app := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTeapot) })
	h := p.Wrap(app)
	if get(t, h, LivePath) != 200 || get(t, h, ReadyPath) != 200 {
		t.Fatal("sano debe responder 200 en las dos")
	}
	if get(t, h, "/api/otra") != http.StatusTeapot {
		t.Fatal("lo demas debe ir a la app")
	}
	dbErr = errors.New("sin base")
	if get(t, h, LivePath) != 200 || get(t, h, ReadyPath) != 503 {
		t.Fatal("sin base sigue vivo pero no listo")
	}
	dbErr = nil
	p.Drain()
	if get(t, h, LivePath) != 200 || get(t, h, ReadyPath) != 503 {
		t.Fatal("al apagarse sigue vivo pero no listo")
	}
}
