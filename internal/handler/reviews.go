package handler

import (
	"context"
	"errors"
	"fmt"
	"github.com/marlon/edu-trace/internal/ai"
	"github.com/marlon/edu-trace/internal/auth"
	"github.com/marlon/edu-trace/internal/model"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

const maxReviewFeedbackLen = 20000 // caracteres maximos de la retroalimentacion del profesor

// maneja el panel de revision del profesor
type ReviewsHandler struct {
	store *auth.Store // base de datos
	ollama Assistant // nil si Ollama no está disponible
}

// datos listos para pedir la propuesta a la IA, sin nombre ni email del estudiante
type draftTask struct {
	TeacherID string // profesor que pidió la propuesta
	SubmissionID string // entrega a revisar
	Input ai.ReviewInput // datos para la IA
	RAEIDs []string // ids de los RAE en orden
}

// crea el manejador
func NewReviewsHandler(store *auth.Store, ollama Assistant) *ReviewsHandler {
	return &ReviewsHandler{store: store, ollama: ollama}
}

// revision con datos extra para el panel
type reviewResponse struct {
	*auth.Review // la revision
	GradeFrom string `json:"grade_source"` // de donde viene la nota
	AIJob *auth.JobState `json:"ai_job,omitempty"` // estado en la cola de la IA
	AIAvailable bool `json:"ai_available"` // hay IA configurada
}

// valida una nota y la redondea a un decimal, nil es valido y significa sin nota
func validGrade(g *float64) (*float64, bool) {
	if g == nil { // sin nota
		return nil, true
	}
	if math.IsNaN(*g) || math.IsInf(*g, 0) { // numeros invalidos
		return nil, false
	}
	v := math.Round(*g*10) / 10 // un decimal
	if v < 0 || v > ai.GradeMax { // fuera de 0 a 5
		return nil, false
	}
	return &v, true
}

// GET de la revision de una entrega
func (h *ReviewsHandler) Get(w http.ResponseWriter, r *http.Request) {
	teacher := auth.UserFrom(r.Context())
	rev, err := h.store.ReviewForTeacher(teacher.ID, r.PathValue("id")) // revision guardada o vacia
	if err != nil {
		writeStoreErr(w, err, "cargar la revision")
		return
	}
	h.respond(w, teacher.ID, rev)
}

// POST para pedir a la IA una propuesta ahora
func (h *ReviewsHandler) Draft(w http.ResponseWriter, r *http.Request) {
	if h.ollama == nil { // no hay IA
		writeJSON(w, http.StatusServiceUnavailable, model.ErrorResponse{Error: "Ollama no está configurado. La propuesta con IA no está disponible."})
		return
	}
	teacher := auth.UserFrom(r.Context())
	id := r.PathValue("id") // entrega
	start := time.Now() // inicio del cronometro
	rev, err := h.generate(r.Context(), teacher.ID, id, false) // genera y guarda la propuesta
	h.store.RecordAIRequest(auth.AIRequest{Kind: auth.AIKindDraft, GroupID: h.store.SubmissionGroup(id), Role: teacher.Role,
		TotalMs: time.Since(start).Milliseconds(), OK: err == nil, Error: errText(err)})
	var aiErr *aiError // para saber si el error vino de la IA
	switch {
	case errors.As(err, &aiErr): // fallo la IA, 502
		slog.Error("review draft failed", "submission_id", id, "error", err)
		writeJSON(w, http.StatusBadGateway, model.ErrorResponse{Error: aiErr.Error()})
		return
	case errors.Is(err, errNotOfficial): // era un intento
		writeJSON(w, http.StatusNotFound, model.ErrorResponse{Error: err.Error()})
		return
	case err != nil: // error de la base
		writeStoreErr(w, err, "generar la propuesta")
		return
	}
	h.respond(w, teacher.ID, rev)
}

// envoltura para distinguir errores de la IA de los de la base
type aiError struct{ err error }

// mensaje del error original
func (e *aiError) Error() string { return e.err.Error() }
// permite usar errors.Is con el error original
func (e *aiError) Unwrap() error { return e.err }

var errNotOfficial = errors.New("solo se revisan las entregas oficiales") // los intentos no se revisan

// texto corto del error para las metricas, vacio si no hubo
func errText(err error) string {
	if err == nil {
		return ""
	}
	return auth.JobError(err)
}

// prepara los datos para la IA y los RAE de la materia, sin pedirle a la IA que genere nada
func (h *ReviewsHandler) prepareDraft(teacherID, id string) (*draftTask, error) {
	sub, err := h.store.SubmissionForTeacher(teacherID, id) // entrega completa
	if err != nil {
		return nil, err
	}
	if sub.IsAttempt() { // no se revisan intentos
		return nil, errNotOfficial
	}
	current, err := h.store.ReviewForTeacher(teacherID, id) // revision actual con los RAE
	if err != nil {
		return nil, err
	}
	task := &draftTask{TeacherID: teacherID, SubmissionID: id, Input: ai.ReviewInput{ // datos para la IA, sin nombre ni email del estudiante
		Code: sub.Code,
		Stdin: sub.Stdin,
		Success: sub.Success,
		CompilerOutput: sub.CompilerOutput,
		ProgramOutput: sub.ProgramOutput,
		RunError: sub.RunError,
		ExitCode: sub.ExitCode,
		Tests: sub.Tests,
		Course: h.store.GroupCourseName(sub.GroupID), // materia para elegir documentos
	}}
	for _, r := range current.RAEs { // RAE de la materia
		task.Input.RAEs = append(task.Input.RAEs, ai.RAEInput{Code: r.Code, Description: r.Description})
		task.RAEIDs = append(task.RAEIDs, r.RAEID)
	}
	if sub.AssignmentID != "" { // enunciado y criterios del taller
		if statement, rubric, err := h.store.AssignmentForGrading(teacherID, sub.AssignmentID); err == nil {
			task.Input.Statement, task.Input.Rubric = statement, rubric
		}
	}
	return task, nil
}

// guarda la propuesta de la IA en borrador, valida la nota y traduce los niveles de RAE
func (h *ReviewsHandler) saveDraft(task *draftTask, sug *ai.ReviewSuggestion, model, prompt string, auto bool) (*auth.Review, error) {
	grade, ok := validGrade(&sug.Grade) // valida la nota propuesta
	if !ok { // nota invalida se descarta
		grade = nil
	}
	levels := map[string]string{} // niveles por id de RAE
	for i, raeID := range task.RAEIDs {
		levels[raeID] = sug.Levels[fmt.Sprintf("rae_%d", i+1)] // la IA usa rae_1, rae_2, se traduce al id real
	}
	save := h.store.SaveAIDraft // guardado pedido por el profesor
	if auto { // guardado de la cola automatica
		save = h.store.SaveAutoAIDraft
	}
	return save(task.TeacherID, task.SubmissionID, auth.AIDraft{Feedback: sug.Feedback, Grade: grade, Reason: sug.Reason, Confidence: sug.Confidence,
		Levels: levels, Minutes: sug.Minutes, Model: model, Prompt: prompt})
}

// arma los datos de la entrega, pide la propuesta a la IA y la guarda, auto indica que viene de la cola
func (h *ReviewsHandler) generate(ctx context.Context, teacherID, id string, auto bool) (*auth.Review, error) {
	task, err := h.prepareDraft(teacherID, id) // prepara los datos para la IA
	if err != nil {
		return nil, err
	}
	sug, err := h.ollama.SuggestReview(ctx, task.Input) // pide la propuesta
	if err != nil {
		return nil, &aiError{err: err} // error de la IA
	}
	rev, err := h.saveDraft(task, sug, h.ollama.Model(), h.ollama.PromptVersion(), auto) // valida y guarda el borrador
	if err != nil {
		return nil, err // error de la base
	}
	slog.Info("borrador creado", "submission_id", id, "auto", auto, "ai_grade", sug.Grade, "confidence", sug.Confidence, "minutes", sug.Minutes, "sections_fixed", sug.SectionsFixed)
	return rev, nil
}

// responde la revision con su estado en la cola
func (h *ReviewsHandler) respond(w http.ResponseWriter, teacherID string, rev *auth.Review) {
	job, err := h.store.JobFor(teacherID, rev.SubmissionID) // estado en la cola
	if err != nil {
		slog.Error("estado de la cola de IA", "submission_id", rev.SubmissionID, "error", err)
	}
	writeJSON(w, http.StatusOK, reviewResponse{Review: rev, GradeFrom: rev.GradeSource(), AIJob: job, AIAvailable: h.ollama != nil})
}

// POST para descartar la propuesta de la IA
func (h *ReviewsHandler) Discard(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ElapsedMs int64 `json:"elapsed_ms"` // tiempo que llevaba revisando
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	teacher := auth.UserFrom(r.Context())
	id := r.PathValue("id")
	rev, err := h.store.DiscardAIDraft(teacher.ID, id) // descarta
	if errors.Is(err, auth.ErrAlreadyReturned) || errors.Is(err, auth.ErrNoAIDraft) { // ya devuelta o sin propuesta
		writeJSON(w, http.StatusConflict, model.ErrorResponse{Error: err.Error()})
		return
	}
	if err != nil {
		writeStoreErr(w, err, "descartar la propuesta")
		return
	}
	h.addTime(teacher.ID, rev, req.ElapsedMs) // suma el tiempo
	slog.Info("review draft discarded", "submission_id", id)
	h.respond(w, teacher.ID, rev)
}

// suma tiempo de revision sin fallar la peticion si no se puede
func (h *ReviewsHandler) addTime(teacherID string, rev *auth.Review, ms int64) {
	added, err := h.store.AddReviewTime(teacherID, rev.SubmissionID, ms) // guarda el tiempo
	if err != nil {
		slog.Error("tiempo de revisión", "submission_id", rev.SubmissionID, "error", err)
	}
	rev.ReviewMs += added // actualiza la copia en memoria
}

// POST para sumar tiempo de revision cuando el profesor sale del panel
func (h *ReviewsHandler) AddTime(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ElapsedMs int64 `json:"elapsed_ms"` // tiempo en milisegundos
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if _, err := h.store.AddReviewTime(auth.UserFrom(r.Context()).ID, r.PathValue("id"), req.ElapsedMs); err != nil {
		writeStoreErr(w, err, "guardar el tiempo de revisión")
		return
	}
	w.WriteHeader(http.StatusNoContent) // 204 sin cuerpo
}

// GET de la bitacora de una entrega
func (h *ReviewsHandler) Audit(w http.ResponseWriter, r *http.Request) {
	list, err := h.store.SubmissionAudit(auth.UserFrom(r.Context()).ID, r.PathValue("id"))
	if err != nil {
		writeStoreErr(w, err, "cargar la bitácora")
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// PUT para guardar la revision del profesor y opcionalmente devolverla
func (h *ReviewsHandler) Save(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Feedback string `json:"feedback"` // retroalimentacion
		Grade *float64 `json:"grade"` // nota
		Return bool `json:"return"` // devolver al estudiante
		RAELevels map[string]string `json:"rae_levels"` // niveles por RAE
		Scores map[string]float64 `json:"criteria_scores"` // puntajes por criterio
		ElapsedMs int64 `json:"elapsed_ms"` // tiempo de revision
	}
	if !decodeJSONLimit(w, r, &req, 256*1024) { // hasta 256 KB
		return
	}

	feedback := strings.TrimSpace(req.Feedback) // quita espacios
	if utf8.RuneCountInString(feedback) > maxReviewFeedbackLen { // muy larga
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: "la retroalimentación supera los 20.000 caracteres"})
		return
	}
	if req.Return && feedback == "" { // no se devuelve sin texto
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: "escribe la retroalimentación antes de devolverla"})
		return
	}
	grade, ok := validGrade(req.Grade) // valida la nota
	if !ok {
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: "la nota debe estar entre 0.0 y 5.0"})
		return
	}

	if len(req.RAELevels) > 50 { // evita listas enormes
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: "demasiados RAE"})
		return
	}
	for _, l := range req.RAELevels {
		if !auth.ValidLevel(l) { // nivel desconocido
			writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: "el nivel de cada RAE debe ser bajo, medio o alto"})
			return
		}
	}

	teacher := auth.UserFrom(r.Context())
	rev, err := h.store.SaveTeacherReview(teacher.ID, r.PathValue("id"), feedback, grade, req.Return, req.RAELevels, req.Scores) // guarda, registra y avisa si se devolvio
	if errors.Is(err, auth.ErrInvalidScore) { // puntaje fuera de rango
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: err.Error()})
		return
	}
	if err != nil {
		writeStoreErr(w, err, "guardar la revisión")
		return
	}
	h.addTime(teacher.ID, rev, req.ElapsedMs) // suma el tiempo
	slog.Info("review saved", "submission_id", rev.SubmissionID, "returned", req.Return, "grade_source", rev.GradeSource())
	h.respond(w, teacher.ID, rev)
}
