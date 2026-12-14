package advices

import (
	"crypto/subtle"
	"encoding/json"
	"log/slog"
	"net/http"
	"github.com/marlon/edu-trace/internal/model"
)

// rutas y cabecera del servicio de avisos
const (
	EventsPath = "/events" // eventos del outbox del core
	HealthPath = "/health" // revisa la base
	TokenHeader = "X-Internal-Token" // clave compartida con el core
	maxRequest = 1 << 20 // 1 MB por peticion
	maxIDs = 100 // avisos que se marcan como leidos por peticion
)

// evento del outbox tal como lo manda el core
type Event struct {
	ID int64 `json:"id"` // numero del evento en el outbox del core, evita duplicados
	Topic string `json:"topic"` // notice o user_deleted
	Payload json.RawMessage `json:"payload"` // datos del evento
}

// rutas del servicio, toda peticion debe traer la clave del core, mailOn dice si hay SMTP configurado
func NewHandler(s *Store, token string, mailOn bool) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+EventsPath, func(w http.ResponseWriter, r *http.Request) { // entrega de un evento
		var ev Event
		if !decode(w, r, &ev) {
			return
		}
		if err := s.Apply(r.Context(), ev); err != nil { // el core lo reintenta en el siguiente ciclo
			fail(w, "aplicar evento", err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /users/{id}/notifications", func(w http.ResponseWriter, r *http.Request) { // campana
		list, err := s.List(r.PathValue("id"))
		if err != nil {
			fail(w, "listar avisos", err)
			return
		}
		list.EmailAvailable = mailOn // el que sabe si hay correo es este servicio
		writeJSON(w, http.StatusOK, list)
	})
	mux.HandleFunc("POST /users/{id}/notifications/read", func(w http.ResponseWriter, r *http.Request) { // marcar leidos
		var req struct {
			IDs []int64 `json:"ids"` // vacio marca todos
		}
		if !decode(w, r, &req) {
			return
		}
		if len(req.IDs) > maxIDs { // limita la cantidad
			req.IDs = req.IDs[:maxIDs]
		}
		if err := s.MarkRead(r.PathValue("id"), req.IDs); err != nil {
			fail(w, "marcar avisos", err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("PUT /users/{id}/email", func(w http.ResponseWriter, r *http.Request) { // preferencia de correo
		var req struct {
			Enabled bool `json:"enabled"` // recibir correos
		}
		if !decode(w, r, &req) {
			return
		}
		if err := s.SetEmail(r.PathValue("id"), req.Enabled); err != nil {
			fail(w, "guardar preferencia", err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /users/{id}/export", func(w http.ResponseWriter, r *http.Request) { // exportacion de datos personales
		items, err := s.Export(r.PathValue("id"))
		if err != nil {
			fail(w, "exportar avisos", err)
			return
		}
		if items == nil { // lista vacia en vez de null
			items = []model.Notification{}
		}
		writeJSON(w, http.StatusOK, items)
	})
	mux.HandleFunc("GET "+HealthPath, func(w http.ResponseWriter, r *http.Request) { // revisa la base
		if err := s.Ping(); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { // valida la clave antes de cualquier ruta
		if subtle.ConstantTimeCompare([]byte(r.Header.Get(TokenHeader)), []byte(token)) != 1 { // comparacion sin filtrar tiempos
			http.Error(w, "no autorizado", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// lee el cuerpo JSON con limite de tamaño, si falla responde 400
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequest)).Decode(v); err != nil {
		http.Error(w, "petición inválida", http.StatusBadRequest)
		return false
	}
	return true
}

// registra el error y responde 500 sin detalles
func fail(w http.ResponseWriter, action string, err error) {
	slog.Error(action, "error", err)
	http.Error(w, "error interno", http.StatusInternalServerError)
}

// responde JSON con el estado dado
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
