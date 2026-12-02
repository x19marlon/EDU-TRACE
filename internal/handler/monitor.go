package handler

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/marlon/edu-trace/internal/auth"
	"github.com/marlon/edu-trace/internal/model"
)

const maxMonitorFeedbackLen = 5000 // caracteres maximos de un comentario de monitor

// maneja las rutas del monitor
type MonitorHandler struct {
	store *auth.Store // base de datos
}

// crea el manejador
func NewMonitorHandler(store *auth.Store) *MonitorHandler {
	return &MonitorHandler{store: store}
}

// entrega en una lista con su estado de revision, cola y preguntas
type submissionItem struct {
	auth.SubmissionMeta // datos de la entrega
	ReviewState *auth.ReviewState `json:"review_state,omitempty"` // estado de la revision
	MonitorFeedbackCount int `json:"monitor_feedback_count,omitempty"` // comentarios de monitores
	AIJob string `json:"ai_job,omitempty"` // estado en la cola de la IA
	OpenQuestions int `json:"open_questions,omitempty"` // preguntas sin responder
}

// completa una lista de entregas con sus estados, withReview solo para profesores
func submissionItems(store *auth.Store, subs []auth.SubmissionMeta, withReview bool) []submissionItem {
	ids := make([]string, len(subs)) // ids de las entregas
	for i, m := range subs {
		ids[i] = m.ID
	}
	states, jobs := map[string]auth.ReviewState{}, map[string]string{} // vacios para el monitor
	if withReview { // el profesor ve revision y cola
		states, jobs = store.ReviewStates(ids), store.JobStates(ids)
	}
	counts, questions := store.MonitorFeedbackCounts(ids), store.OpenQuestionCounts(ids) // comentarios y preguntas
	out := make([]submissionItem, len(subs))
	for i, m := range subs {
		out[i] = submissionItem{SubmissionMeta: m, MonitorFeedbackCount: counts[m.ID], AIJob: jobs[m.ID], OpenQuestions: questions[m.ID]} // une todo
		if st, ok := states[m.ID]; ok { // tiene revision
			out[i].ReviewState = &st
		}
	}
	return out
}

// entrega completa con comentarios, marcas y preguntas
type submissionView struct {
	*auth.Submission // la entrega
	MonitorFeedback []auth.MonitorFeedback `json:"monitor_feedback,omitempty"` // comentarios de monitores
	Annotations []auth.Annotation `json:"annotations"` // marcas visibles para el usuario
	Questions []auth.Question `json:"questions"` // preguntas
}

// GET de las clases del monitor
func (h *MonitorHandler) Groups(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, h.store.MonitorGroups(auth.UserFrom(r.Context()).ID))
}

// GET del detalle de una clase del monitor
func (h *MonitorHandler) Group(w http.ResponseWriter, r *http.Request) {
	g, err := h.store.GroupForMonitor(auth.UserFrom(r.Context()).ID, r.PathValue("id"))
	if err != nil {
		writeStoreErr(w, err, "cargar la clase")
		return
	}
	writeJSON(w, http.StatusOK, g)
}

// GET de las entregas de una clase del monitor
func (h *MonitorHandler) Submissions(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query() // filtros por estudiante y tipo
	subs, err := h.store.MonitorGroupSubmissions(auth.UserFrom(r.Context()).ID, r.PathValue("id"), q.Get("student"), q.Get("kind"))
	if err != nil {
		writeStoreErr(w, err, "cargar las entregas")
		return
	}
	writeJSON(w, http.StatusOK, submissionItems(h.store, subs, false)) // sin datos de revision
}

// GET de los talleres de una clase del monitor
func (h *MonitorHandler) Assignments(w http.ResponseWriter, r *http.Request) {
	list, err := h.store.MonitorGroupAssignments(auth.UserFrom(r.Context()).ID, r.PathValue("id"))
	if err != nil {
		writeStoreErr(w, err, "cargar los talleres")
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// GET de una entrega completa para el monitor
func (h *MonitorHandler) Submission(w http.ResponseWriter, r *http.Request) {
	sub, err := h.store.SubmissionForMonitor(auth.UserFrom(r.Context()).ID, r.PathValue("id")) // solo de sus clases
	if err != nil {
		writeStoreErr(w, err, "cargar la entrega")
		return
	}
	user := auth.UserFrom(r.Context())
	writeJSON(w, http.StatusOK, submissionView{Submission: sub, MonitorFeedback: h.store.MonitorFeedbackFor(sub.ID), Annotations: h.store.AnnotationsFor(user, sub.ID), Questions: h.store.QuestionsFor(sub.ID)})
}

// POST para comentar una entrega
func (h *MonitorHandler) AddFeedback(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Body string `json:"body"`
	}
	if !decodeJSONLimit(w, r, &req, 64*1024) { // hasta 64 KB
		return
	}
	body := strings.TrimSpace(req.Body) // quita espacios
	if n := utf8.RuneCountInString(body); n == 0 || n > maxMonitorFeedbackLen { // vacio o muy largo
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: "escribe la retroalimentación (máximo 5000 caracteres)"})
		return
	}
	user := auth.UserFrom(r.Context())
	f, err := h.store.AddMonitorFeedback(user.ID, r.PathValue("id"), body) // guarda y avisa al estudiante
	if errors.Is(err, auth.ErrAttemptFeedback) { // era un intento, no una entrega
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: err.Error()})
		return
	}
	if err != nil {
		writeStoreErr(w, err, "guardar la retroalimentación")
		return
	}
	slog.Info("monitor feedback added", "monitor_id", user.ID, "submission_id", f.SubmissionID)
	writeJSON(w, http.StatusCreated, f)
}

// DELETE de un comentario de monitor
func (h *MonitorHandler) DeleteFeedback(w http.ResponseWriter, r *http.Request) {
	if err := h.store.DeleteMonitorFeedback(auth.UserFrom(r.Context()), r.PathValue("id")); err != nil {
		writeStoreErr(w, err, "eliminar la retroalimentación")
		return
	}
	w.WriteHeader(http.StatusNoContent) // 204 sin cuerpo
}
