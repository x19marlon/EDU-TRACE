package handler

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/marlon/edu-trace/internal/auth"
	"github.com/marlon/edu-trace/internal/model"
	"github.com/marlon/edu-trace/internal/practice"
	"github.com/marlon/edu-trace/internal/similarity"
)

const similarityThreshold = 0.5 // se reportan los pares con 50 por ciento o mas de similitud

// POST para compartir la materia con otro profesor
func (h *ClassesHandler) AddCoTeacher(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email string `json:"email"` // email del profesor
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	user := auth.UserFrom(r.Context())
	t, err := h.store.AddCoTeacher(user.ID, r.PathValue("id"), strings.TrimSpace(req.Email)) // lo agrega a la materia
	switch {
	case errors.Is(err, auth.ErrTeacherNotFound): // no hay profesor con ese email
		writeJSON(w, http.StatusNotFound, model.ErrorResponse{Error: err.Error()})
		return
	case errors.Is(err, auth.ErrAlreadyTeacher): // ya estaba
		writeJSON(w, http.StatusConflict, model.ErrorResponse{Error: err.Error()})
		return
	case err != nil:
		writeStoreErr(w, err, "agregar al profesor")
		return
	}
	slog.Info("co-teacher added", "user_id", user.ID, "course_id", r.PathValue("id"), "teacher_id", t.ID)
	writeJSON(w, http.StatusCreated, t)
}

// DELETE de un coprofesor o salir de una materia compartida
func (h *ClassesHandler) RemoveCoTeacher(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFrom(r.Context())
	if err := h.store.RemoveCoTeacher(user.ID, r.PathValue("id"), r.PathValue("teacher")); err != nil {
		writeStoreErr(w, err, "retirar al profesor")
		return
	}
	slog.Info("co-teacher removed", "user_id", user.ID, "course_id", r.PathValue("id"), "teacher_id", r.PathValue("teacher"))
	w.WriteHeader(http.StatusNoContent) // 204 sin cuerpo
}

// POST para copiar la materia al siguiente periodo
func (h *ClassesHandler) CloneCourse(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"` // nombre de la copia, opcional
		CloseOld bool `json:"close_old"` // cerrar la materia original
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Name != "" { // valida el nombre si se dio
		name, ok := validName(w, req.Name, "materia")
		if !ok {
			return
		}
		req.Name = name
	}
	user := auth.UserFrom(r.Context())
	id, err := h.store.CloneCourse(user.ID, r.PathValue("id"), req.Name, req.CloseOld) // copia la materia
	if err != nil && id == "" { // no se pudo copiar
		writeStoreErr(w, err, "copiar la materia")
		return
	}
	if err != nil { // se copio pero no se pudo cerrar la original
		slog.Error("cerrar la materia copiada", "course_id", r.PathValue("id"), "error", err)
	}
	slog.Info("course cloned", "user_id", user.ID, "from", r.PathValue("id"), "to", id)
	writeJSON(w, http.StatusCreated, map[string]string{"id": id})
}

// GET de las alertas tempranas de la clase
func (h *ClassesHandler) StudentAlerts(w http.ResponseWriter, r *http.Request) {
	alerts, err := h.store.StudentAlerts(auth.UserFrom(r.Context()).ID, r.PathValue("id"), time.Now())
	if err != nil {
		writeStoreErr(w, err, "calcular las alertas")
		return
	}
	writeJSON(w, http.StatusOK, alerts)
}

// GET del reporte imprimible de un estudiante
func (h *ClassesHandler) StudentReport(w http.ResponseWriter, r *http.Request) {
	rep, err := h.store.StudentReport(auth.UserFrom(r.Context()).ID, r.PathValue("id"), r.PathValue("student"), time.Now())
	if err != nil {
		writeStoreErr(w, err, "preparar el reporte")
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

// estudiante de un par similar
type similarStudent struct {
	StudentID string `json:"student_id"` // id
	Name string `json:"name"` // nombre
	SubmissionID string `json:"submission_id"` // entrega comparada
}

// par de entregas parecidas
type similarPair struct {
	A similarStudent `json:"a"` // primer estudiante
	B similarStudent `json:"b"` // segundo estudiante
	Score float64 `json:"score"` // similitud
}

// GET de los pares de entregas parecidas de un taller
func (h *ClassesHandler) Similarity(w http.ResponseWriter, r *http.Request) {
	assignment := r.URL.Query().Get("assignment") // taller a comparar
	if assignment == "" { // hace falta el taller
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: "elige un taller"})
		return
	}
	docs, err := h.store.SimilarityInput(auth.UserFrom(r.Context()).ID, r.PathValue("id"), assignment) // ultima entrega de cada estudiante
	if err != nil {
		writeStoreErr(w, err, "comparar las entregas")
		return
	}
	byID := map[string]auth.SimilarityDoc{} // datos por entrega
	codes := map[string]string{} // codigo por entrega
	for _, d := range docs {
		byID[d.SubmissionID] = d
		codes[d.SubmissionID] = d.Code
	}
	out := []similarPair{} // pares encontrados
	for _, p := range similarity.Compare(codes, similarityThreshold) { // compara todas contra todas
		a, b := byID[p.A], byID[p.B]
		out = append(out, similarPair{
			A: similarStudent{StudentID: a.StudentID, Name: a.StudentName, SubmissionID: a.SubmissionID},
			B: similarStudent{StudentID: b.StudentID, Name: b.StudentName, SubmissionID: b.SubmissionID},
			Score: p.Score,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"compared": len(docs), "pairs": out}) // cuantas se compararon y los pares
}

// GET del progreso del estudiante en sus clases y en la practica
func (h *ClassesHandler) MyProgress(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFrom(r.Context())
	groups, err := h.store.StudentProgress(user.ID) // progreso por clase
	if err != nil {
		writeStoreErr(w, err, "cargar tu progreso")
		return
	}
	results, err := h.store.PracticeResults(user.ID) // resultados de practica
	if err != nil {
		writeStoreErr(w, err, "cargar tu práctica")
		return
	}
	solved := 0 // ejercicios resueltos
	for _, res := range results {
		if res.SolvedAt != nil { // lo resolvio alguna vez
			solved++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"groups": groups, "practice": map[string]int{"solved": solved, "total": len(practice.All())}})
}

// ejercicio con el resultado del estudiante
type exerciseView struct {
	practice.Exercise // ejercicio
	Result *auth.PracticeResult `json:"result,omitempty"` // resultado si lo intento
}

// GET del banco de ejercicios con el resultado de cada uno
func (h *ClassesHandler) PracticeList(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFrom(r.Context())
	results := map[string]auth.PracticeResult{} // vacio para profesores
	if user.IsLearner() { // solo estudiantes y monitores tienen resultados
		var err error
		if results, err = h.store.PracticeResults(user.ID); err != nil {
			writeStoreErr(w, err, "cargar tu práctica")
			return
		}
	}
	out := []exerciseView{} // lista vacia en vez de nil
	for _, e := range practice.All() { // version publica de cada ejercicio
		v := exerciseView{Exercise: e}
		if res, ok := results[e.ID]; ok { // tiene resultado
			v.Result = &res
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, out)
}

// valida los casos propios del estudiante y los marca como propios
func ownTests(in []model.TestCase) ([]model.TestCase, error) {
	if len(in) == 0 { // no envio casos
		return nil, nil
	}
	tests, err := auth.NormalizeTests(in) // mismas reglas que los del profesor
	if err != nil {
		return nil, err
	}
	for i := range tests {
		tests[i].ID, tests[i].Own, tests[i].Hidden = fmt.Sprintf("propio-%d", i+1), true, false // id propio, nunca ocultos
	}
	return tests, nil
}

// titulo y enunciado de un ejercicio de practica, vacio si no existe
func exerciseStatement(id string) string {
	if e, ok := practice.Get(id); ok {
		return e.Title + "\n" + e.Statement
	}
	return ""
}
