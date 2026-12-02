package handler

import (
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/marlon/edu-trace/internal/auth"
	"github.com/marlon/edu-trace/internal/model"
)

// ChatHandler handles interactive tutoring chat requests with SSE streaming.
type ChatHandler struct {
	ollama Assistant // servicio de IA
	modelName string // nombre del modelo
	store *auth.Store // base de datos
	limit *auth.LoginLimiter // limite de pedidos por hora
}

// NewChatHandler creates a new ChatHandler.
func NewChatHandler(ollama Assistant, modelName string, store *auth.Store, limit *auth.LoginLimiter) *ChatHandler {
	return &ChatHandler{ollama: ollama, modelName: modelName, store: store, limit: limit}
}

// POST /api/chat, responde el mensaje del estudiante por partes con SSE
func (h *ChatHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req model.ChatRequest
	r.Body = http.MaxBytesReader(w, r.Body, 4*maxFeedbackCodeSize) // limite del cuerpo con codigo e historial
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil { // lee la conversacion
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{
			Error: "cuerpo de solicitud inválido",
			Details: err.Error(),
		})
		return
	}

	if len(req.Messages) == 0 { // hace falta un mensaje
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{
			Error: "se requiere al menos un mensaje en el chat",
		})
		return
	}

	user := auth.UserFrom(r.Context())
	if !aiAllowed(w, h.store, h.limit, user, req.AssignmentID) { // revisa modo de la clase, evaluaciones y limite por hora
		return
	}

	var statement string // enunciado para dar contexto
	if req.AssignmentID != "" { // enunciado del taller si puede verlo
		st, err := h.store.AssignmentStatement(user, req.AssignmentID)
		if err == nil {
			statement = st
		}
	} else if req.ExerciseID != "" { // o del ejercicio de practica
		statement = exerciseStatement(req.ExerciseID)
	}

	req.Course = h.store.CourseName(user, req.GroupID, req.AssignmentID) // materia para elegir los documentos

	slog.Info("chat message received",
		"user_id", user.ID,
		"messages_count", len(req.Messages),
		"code_size", len(req.Code),
	)

	stats := streamSSE(w, h.modelName, func(onToken, _ func(string)) error { // envia por partes
		return h.ollama.StreamChat(r.Context(), req, statement, onToken) // pide la respuesta a la IA
	})
	h.store.RecordAIRequest(stats.record(h.ollama, auth.AIKindChat, h.store.AssignmentGroup(req.AssignmentID), user.Role)) // guarda la metrica
}
