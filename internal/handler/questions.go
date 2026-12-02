package handler

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/marlon/edu-trace/internal/auth"
	"github.com/marlon/edu-trace/internal/model"
)

// largos maximos de textos
const (
	maxQuestionLen = 1000 // pregunta
	maxAnswerLen = 5000 // respuesta
	maxRatingComment = 500 // comentario de valoracion
)

// limpia y valida un texto obligatorio, si falla ya respondio el error
func textField(w http.ResponseWriter, text string, max int, what string) (string, bool) {
	text = strings.TrimSpace(text) // quita espacios
	if n := utf8.RuneCountInString(text); n < 2 || n > max { // muy corto o muy largo
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: "escribe " + what + " (máximo " + strconv.Itoa(max) + " caracteres)"})
		return "", false
	}
	return text, true
}

// POST del estudiante para preguntar sobre la revision de su entrega
func (h *ClassesHandler) AskQuestion(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Body string `json:"body"` // texto de la pregunta
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	body, ok := textField(w, req.Body, maxQuestionLen, "tu pregunta") // valida el texto
	if !ok {
		return
	}
	user := auth.UserFrom(r.Context())
	q, err := h.store.AskQuestion(user.ID, r.PathValue("id"), body) // guarda la pregunta y avisa al profesor
	if errors.Is(err, auth.ErrTooManyQuestions) { // limite de preguntas
		writeJSON(w, http.StatusConflict, model.ErrorResponse{Error: err.Error()})
		return
	}
	if err != nil {
		writeStoreErr(w, err, "enviar tu pregunta")
		return
	}
	slog.Info("feedback question asked", "user_id", user.ID, "submission_id", q.SubmissionID)
	writeJSON(w, http.StatusCreated, q) // devuelve la pregunta creada
}

// POST del profesor o monitor para responder una pregunta
func (h *ClassesHandler) AnswerQuestion(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Answer string `json:"answer"` // texto de la respuesta
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	answer, ok := textField(w, req.Answer, maxAnswerLen, "la respuesta") // valida el texto
	if !ok {
		return
	}
	user := auth.UserFrom(r.Context())
	q, err := h.store.AnswerQuestion(user, r.PathValue("id"), answer) // guarda la respuesta y avisa al estudiante
	if err != nil {
		writeStoreErr(w, err, "responder la pregunta")
		return
	}
	slog.Info("feedback question answered", "user_id", user.ID, "question_id", q.ID)
	writeJSON(w, http.StatusOK, q)
}

// GET de las preguntas sin responder del profesor
func (h *ClassesHandler) OpenQuestions(w http.ResponseWriter, r *http.Request) {
	list, err := h.store.TeacherOpenQuestions(auth.UserFrom(r.Context()).ID)
	if err != nil {
		writeStoreErr(w, err, "cargar las preguntas")
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// POST del estudiante para decir si entendio una retroalimentacion
func (h *ClassesHandler) RateFeedback(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Kind string `json:"kind"` // revision o retroalimentacion inmediata
		SubmissionID string `json:"submission_id"` // entrega si es una revision
		AssignmentID string `json:"assignment_id"` // taller si es inmediata
		Understood string `json:"understood"` // si, parcial o no
		Comment string `json:"comment"` // comentario opcional
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if utf8.RuneCountInString(req.Comment) > maxRatingComment { // comentario muy largo
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: "el comentario tiene máximo 500 caracteres"})
		return
	}
	user := auth.UserFrom(r.Context())
	var err error
	if req.Kind == auth.RatingReview { // valoracion de una revision devuelta
		err = h.store.RateReview(user.ID, req.SubmissionID, req.Understood, req.Comment)
	} else { // valoracion de la IA inmediata
		err = h.store.RateInstant(user.ID, req.Kind, req.AssignmentID, req.Understood, req.Comment)
	}
	if errors.Is(err, auth.ErrInvalidRating) { // respuesta o tipo invalido
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: err.Error()})
		return
	}
	if err != nil {
		writeStoreErr(w, err, "guardar tu respuesta")
		return
	}
	w.WriteHeader(http.StatusNoContent) // 204 sin cuerpo
}
