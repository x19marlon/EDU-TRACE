package handler

import (
	"net/http"
	"time"
	"github.com/marlon/edu-trace/internal/auth"
)

const queueStallAfter = 30 * time.Minute // la cola se considera trabada tras 30 minutos sin avanzar

// maneja GET /api/health para el monitoreo y el despliegue
type HealthHandler struct {
	store *auth.Store // base de datos
	drafts *DraftQueue // cola de la IA
	dataDir string // carpeta de datos para medir el disco
	minFree int // porcentaje minimo de disco libre
	runner Runner // compilador y ejecutor de tests para revisar el sandbox
	notices Notices // para enviar notificaciones
}

// crea el manejador de salud
func NewHealthHandler(store *auth.Store, drafts *DraftQueue, dataDir string, minFree int, runner Runner, notices Notices) *HealthHandler {
	return &HealthHandler{store: store, drafts: drafts, dataDir: dataDir, minFree: minFree, runner: runner, notices: notices}
}

// revisa base, IA, disco y cola y responde el estado general
func (h *HealthHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	checks := map[string]bool{"base": h.store.Ping() == nil, "ia": h.drafts.available(r.Context()), "sandbox": h.runner.Ping(r.Context()) == nil} // base, IA y sandbox
	free, err := freePercent(h.dataDir) // disco libre
	checks["disco"] = err == nil && free >= float64(h.minFree) // suficiente espacio
	stalled, err := h.store.QueueStalled(time.Now(), queueStallAfter) // cola trabada
	checks["cola"] = err == nil && !stalled
	checks["avisos"] = h.notices.Ping(r.Context()) == nil // campana de avisos
	status, code := "ok", http.StatusOK // estado por defecto
	for _, ok := range checks { // si algo falla queda degradado
		if !ok {
			status = "degradado"
		}
	}
	if !checks["base"] { // sin base el servicio esta caido y responde 503
		status, code = "caido", http.StatusServiceUnavailable
	}
	writeJSON(w, code, map[string]any{"status": status, "checks": checks})
}
