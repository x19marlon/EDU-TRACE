package aiservice


import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"log/slog"
	"net/http"
	"github.com/marlon/edu-trace/internal/ai"
)

// rutas del servicio de IA
func NewHandler(b Backend, token string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+FeedbackPath, func(w http.ResponseWriter, r *http.Request) { // retroalimentacion formal o informal
		var req feedbackRequest
		if !decode(w, r, &req) {
			return
		}
		req.Request.Course = req.Course // la materia viaja aparte
		stream(w, r, b, func(ctx context.Context, onToken, onReplace func(string)) (*ai.Checks, error) {
			checks, err := b.StreamFeedback(ctx, req.Request, req.Statement, req.Rubric, onToken, onReplace)
			return &checks, err
		})
	})
	mux.HandleFunc("POST "+HintPath, func(w http.ResponseWriter, r *http.Request) { // pista graduada
		var req hintRequest
		if !decode(w, r, &req) {
			return
		}
		req.Request.Course = req.Course
		stream(w, r, b, func(ctx context.Context, onToken, _ func(string)) (*ai.Checks, error) {
			return nil, b.StreamHint(ctx, req.Request, req.Statement, onToken)
		})
	})
	mux.HandleFunc("POST "+ChatPath, func(w http.ResponseWriter, r *http.Request) { // chat con el tutor
		var req chatRequest
		if !decode(w, r, &req) {
			return
		}
		req.Request.Course = req.Course
		stream(w, r, b, func(ctx context.Context, onToken, _ func(string)) (*ai.Checks, error) {
			return nil, b.StreamChat(ctx, req.Request, req.Statement, onToken)
		})
	})
	mux.HandleFunc("POST "+AnalysisPath, func(w http.ResponseWriter, r *http.Request) { // analisis del proceso
		var req analysisRequest
		if !decode(w, r, &req) {
			return
		}
		stream(w, r, b, func(ctx context.Context, onToken, _ func(string)) (*ai.Checks, error) {
			return nil, b.StreamAnalysis(ctx, req.Entries, req.Course, onToken)
		})
	})
	mux.HandleFunc("POST "+ReviewPath, func(w http.ResponseWriter, r *http.Request) { // propuesta de revision, sin stream
		var in ai.ReviewInput
		if !decode(w, r, &in) {
			return
		}
		sug, err := b.SuggestReview(r.Context(), in)
		if err != nil { // 502: la peticion estaba bien pero la IA fallo
			slog.Error("propuesta de revisión", "error", err)
			writeJSON(w, http.StatusBadGateway, statusReply{Error: err.Error(), Code: errorCode(err)})
			return
		}
		writeJSON(w, http.StatusOK, reviewReply{Suggestion: sug, SectionsFixed: sug.SectionsFixed, Model: b.Model(), Prompt: b.PromptVersion()})
	})
	mux.HandleFunc("GET "+HealthPath, func(w http.ResponseWriter, r *http.Request) { // revisa Ollama
		reply := statusReply{Model: b.Model(), Prompt: b.PromptVersion()} // el core guarda estos datos en cada registro de IA
		if err := b.Ping(r.Context()); err != nil { // Ollama no responde
			reply.Error = err.Error()
			writeJSON(w, http.StatusServiceUnavailable, reply)
			return
		}
		writeJSON(w, http.StatusOK, reply)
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
		writeJSON(w, http.StatusBadRequest, statusReply{Error: "petición inválida: " + err.Error()})
		return false
	}
	return true
}

// envia la respuesta del modelo como NDJSON, una linea por evento, y cierra con done o error
func stream(w http.ResponseWriter, r *http.Request, b Backend, run func(ctx context.Context, onToken, onReplace func(string)) (*ai.Checks, error)) {
	flusher, ok := w.(http.Flusher) // hace falta enviar cada parte sin esperar al final
	if !ok {
		writeJSON(w, http.StatusInternalServerError, statusReply{Error: "streaming no soportado"})
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	enc := json.NewEncoder(w) // cada Encode escribe una linea
	send := func(ev event) { // escribe y envia ya
		enc.Encode(ev)
		flusher.Flush()
	}
	checks, err := run(r.Context(), func(token string) { // si el core corta, r.Context se cancela y Ollama tambien
		send(event{Type: eventToken, Text: token})
	}, func(text string) {
		send(event{Type: eventReplace, Text: text})
	})
	if err != nil { // el error va dentro del stream porque el 200 ya se envio
		if r.Context().Err() == nil { // si el core se fue no es un error de la IA
			slog.Error("respuesta de la IA", "path", r.URL.Path, "error", err)
		}
		send(event{Type: eventError, Text: err.Error(), Code: errorCode(err)})
		return
	}
	send(event{Type: eventDone, Checks: checks, Model: b.Model(), Prompt: b.PromptVersion()}) // cierre con los datos para las metricas
}

// responde JSON con el estado dado
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}