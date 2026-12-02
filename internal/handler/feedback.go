package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"time"
	"github.com/marlon/edu-trace/internal/ai"
	"github.com/marlon/edu-trace/internal/auth"
	"github.com/marlon/edu-trace/internal/model"
)

const maxFeedbackCodeSize = 50 * 1024 // 50 KB

// FeedbackHandler handles POST /api/feedback requests using Server-Sent Events.
type FeedbackHandler struct {
	ollama Assistant // servicio de IA
	modelName string // nombre del modelo
	store *auth.Store // base de datos
	limit *auth.LoginLimiter // limite de pedidos por hora
}

// NewFeedbackHandler creates a handler backed by the given Ollama client.
func NewFeedbackHandler(ollama Assistant, modelName string, store *auth.Store, limit *auth.LoginLimiter) *FeedbackHandler {
	return &FeedbackHandler{ollama: ollama, modelName: modelName, store: store, limit: limit}
}

// POST /api/feedback, retroalimentacion formal, informal o pista por partes con SSE
func (h *FeedbackHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req model.FeedbackRequest

	r.Body = http.MaxBytesReader(w, r.Body, 4*maxFeedbackCodeSize) // limite del cuerpo
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil { // lee la peticion
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{
			Error: "invalid request body",
			Details: err.Error(),
		})
		return
	}

	if len(req.Code) == 0 { // codigo vacio
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{
			Error: "code cannot be empty",
		})
		return
	}

	if len(req.Code) > maxFeedbackCodeSize { // codigo muy largo
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{
			Error: "code exceeds maximum size (50 KB)",
		})
		return
	}

	switch req.Mode { // valida la modalidad
	case "": // por defecto formal
		req.Mode = ai.ModeFormal
	case ai.ModeFormal, ai.ModeInformal: // modalidades validas
	case ai.ModeHint: // pista graduada
		if req.Level < 1 || req.Level > ai.MaxHintLevel { // nivel fuera de rango
			writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: "el nivel de la pista va de 1 a 3"})
			return
		}
		if len(req.Previous) > ai.MaxHintLevel-1 { // no se aceptan mas pistas anteriores de las posibles
			req.Previous = req.Previous[:ai.MaxHintLevel-1]
		}
	default: // modalidad desconocida
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: "tipo de retroalimentación inválido"})
		return
	}

	user := auth.UserFrom(r.Context())
	if !aiAllowed(w, h.store, h.limit, user, req.AssignmentID) { // revisa modo, evaluacion y limite
		return
	}

	// El enunciado del taller solo se usa si el usuario tiene acceso a ese taller.
	var statement, rubric string // contexto del taller
	if req.AssignmentID != "" { // taller elegido
		st, rb, err := h.store.AssignmentContext(user, req.AssignmentID) // enunciado y criterios si puede verlo
		if err != nil {
			writeJSON(w, http.StatusNotFound, model.ErrorResponse{Error: "taller no encontrado"})
			return
		}
		statement, rubric = st, rb
	} else if req.ExerciseID != "" { // ejercicio de practica
		statement = exerciseStatement(req.ExerciseID)
	}

	req.Course = h.store.CourseName(user, req.GroupID, req.AssignmentID) // materia para elegir documentos
	h.store.RecordFeedback(user.ID) // suma a sus estadisticas

	slog.Info("streaming feedback request received",
		"user_id", user.ID,
		"mode", req.Mode,
		"code_size", len(req.Code),
		"compiled", req.Success,
	)

	if req.Mode == ai.ModeHint { // las pistas van por otro camino
		stats := streamSSE(w, h.modelName, func(onToken, _ func(string)) error { // envia la pista por partes
			return h.ollama.StreamHint(r.Context(), req, statement, onToken)
		})
		h.store.RecordAIRequest(stats.record(h.ollama, auth.AIKindHint, h.store.AssignmentGroup(req.AssignmentID), user.Role)) // guarda la metrica
		return
	}

	var checks ai.Checks // si la respuesta traia secciones y calidad
	stats := streamSSE(w, h.modelName, func(onToken, onReplace func(string)) error { // envia la retroalimentacion por partes
		c, err := h.ollama.StreamFeedback(r.Context(), req, statement, rubric, onToken, onReplace)
		checks = c // guarda las revisiones
		return err
	})
	kind := auth.AIKindFormal // tipo para la metrica
	if req.Mode == ai.ModeInformal { // informal
		kind = auth.AIKindInformal
	}
	rec := stats.record(h.ollama, kind, h.store.AssignmentGroup(req.AssignmentID), user.Role) // registro de la metrica
	if stats.err == nil { // solo si termino bien se guardan las revisiones
		rec.SectionsOK, rec.QualityOK = &checks.SectionsOK, &checks.QualityOK
	}
	h.store.RecordAIRequest(rec) // guarda la metrica
}

const supervisedMessage = "En tu clase la retroalimentación de la IA pasa primero por tu profesor: envía tu código y la verás en «Mis entregas» después de su revisión y aprobación." // mensaje cuando la clase esta en modo supervisado

// mensaje cuando hay una evaluacion abierta, con la fecha de fin
func evaluationMessage(e *auth.OpenEvaluation) string {
	return "Hay una evaluación en curso («" + e.Title + "»): la IA y el chat están desactivados hasta el " +
		e.Until.In(time.Local).Format("02/01/2006 a las 15:04") + "."
}

// revisa si el usuario puede usar la IA ahora, si no responde el motivo
func aiAllowed(w http.ResponseWriter, store *auth.Store, limit *auth.LoginLimiter, user *auth.User, assignmentID string) bool {
	if !user.IsLearner() { // profesores siempre pueden
		return true
	}
	block, err := store.StudentAIBlock(user.ID, assignmentID) // modo supervisado o evaluacion
	if err != nil {
		writeStoreErr(w, err, "consultar el modo de la IA")
		return false
	}
	switch {
	case block == nil: // no hay bloqueo, falta el limite por hora
		if limit == nil { // sin limite configurado
			return true
		}
		wait, ok := limit.Take(user.ID) // consume un pedido
		if ok { // quedaban pedidos
			return true
		}
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds())))) // cuantos segundos esperar
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"code": "limite",
			"error": fmt.Sprintf("Llegaste al límite de %d pedidos a la IA por hora. Podrás pedir otro en %d min; mientras tanto, revisa los mensajes del compilador y los casos de prueba.",
				limit.Max(), int(math.Ceil(wait.Minutes())))})
	case block.Code == auth.AIBlockEvaluation: // evaluacion abierta
		writeJSON(w, http.StatusForbidden, map[string]string{"error": evaluationMessage(block.Evaluation), "code": block.Code})
	default: // modo supervisado
		writeJSON(w, http.StatusForbidden, map[string]string{"error": supervisedMessage, "code": block.Code})
	}
	return false
}

// tiempos y error de una respuesta por partes
type streamStats struct {
	firstMs int64 // hasta la primera parte
	totalMs int64 // total
	err error // error si fallo
}

// arma el registro de metrica con modelo y version de prompts
func (st streamStats) record(o Assistant, kind, groupID string, role auth.Role) auth.AIRequest {
	rec := auth.AIRequest{Kind: kind, GroupID: groupID, Role: role, FirstMs: st.firstMs, TotalMs: st.totalMs, OK: st.err == nil,
		Model: o.Model(), PromptVersion: o.PromptVersion()}
	if st.err != nil { // guarda el error recortado
		rec.Error = auth.JobError(st.err)
	}
	return rec
}

// streamSSE envía la respuesta del modelo como Server-Sent Events: un evento por
// trozo de texto, "error" si falla y "done" con el tiempo empleado.
func streamSSE(w http.ResponseWriter, modelName string, run func(onToken, onReplace func(string)) error) streamStats {
	flusher, ok := w.(http.Flusher) // hace falta poder enviar sin esperar al final
	if !ok { // el servidor no soporta streaming
		writeJSON(w, http.StatusInternalServerError, model.ErrorResponse{Error: "streaming not supported"})
		return streamStats{err: errors.New("streaming not supported")}
	}
	w.Header().Set("Content-Type", "text/event-stream") // tipo SSE
	w.Header().Set("Cache-Control", "no-cache") // sin cache
	w.Header().Set("Connection", "keep-alive") // conexion abierta mientras responde

	start := time.Now() // inicio del cronometro
	var first int64 // tiempo hasta la primera parte
	err := run(func(token string) { // cada parte que llega
		if first == 0 { // primera parte, el +1 evita que quede en 0
			first = time.Since(start).Milliseconds() + 1
		}
		payload, _ := json.Marshal(map[string]string{"token": token}) // parte en JSON
		fmt.Fprintf(w, "data: %s\n\n", payload) // evento SSE
		flusher.Flush() // la envia ya
	}, func(text string) { // reemplazo del texto completo cuando EduTrace lo corrige
		payload, _ := json.Marshal(map[string]string{"text": text})
		fmt.Fprintf(w, "event: replace\ndata: %s\n\n", payload) // evento replace
		flusher.Flush()
	})
	elapsed := time.Since(start).Milliseconds() // tiempo total

	if err != nil { // avisa el error al navegador
		slog.Error("Ollama streaming failed", "error", err)
		errPayload, _ := json.Marshal(map[string]string{"error": err.Error()})
		fmt.Fprintf(w, "event: error\ndata: %s\n\n", errPayload) // evento error
		flusher.Flush()
	}

	donePayload, _ := json.Marshal(map[string]any{"model": modelName, "time_ms": elapsed}) // datos del cierre
	fmt.Fprintf(w, "event: done\ndata: %s\n\n", donePayload) // evento done
	flusher.Flush()
	slog.Info("streaming completed", "time_ms", elapsed)
	return streamStats{firstMs: first, totalMs: elapsed, err: err}
}
