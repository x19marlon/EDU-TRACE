package probe

// Sondas de salud para el orquestador (Kubernetes o systemd):
// /livez dice si el proceso sigue vivo y /readyz si puede recibir trafico.

import (
	"context"
	"net/http"
	"sync/atomic"
	"time"
)

const (
	LivePath = "/livez" // proceso vivo, si falla se reinicia
	ReadyPath = "/readyz" // listo para recibir trafico, si falla se saca del balanceo
)

// estado de las sondas de un proceso
type Probes struct {
	draining atomic.Bool // se esta apagando
	ready func(ctx context.Context) error // revisa lo indispensable para atender (la base)
}

// crea las sondas; ready debe ser rapido y revisar solo lo propio, no otros servicios
func New(ready func(ctx context.Context) error) *Probes {
	return &Probes{ready: ready}
}

// marca el proceso como apagandose: /readyz responde 503 para que no le manden mas trafico
func (p *Probes) Drain() { p.draining.Store(true) }

// envuelve el manejador de la app con las dos sondas, que van sin clave ni sesion y no exponen datos
func (p *Probes) Wrap(app http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+LivePath, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok")) // si responde, el proceso esta vivo
	})
	mux.HandleFunc("GET "+ReadyPath, func(w http.ResponseWriter, r *http.Request) {
		if p.draining.Load() { // apagandose
			http.Error(w, "apagando", http.StatusServiceUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second) // la sonda no debe colgarse
		defer cancel()
		if err := p.ready(ctx); err != nil { // sin base no puede atender
			http.Error(w, "no listo", http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte("ok"))
	})
	mux.Handle("/", app) // todo lo demas va a la app
	return mux
}
