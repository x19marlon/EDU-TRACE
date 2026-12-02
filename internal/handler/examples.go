package handler

import (
	"net/http"

	"github.com/marlon/edu-trace/internal/auth"
	"github.com/marlon/edu-trace/internal/examples"
	"github.com/marlon/edu-trace/internal/model"
)

// ejemplo con la marca de si esta activo en la clase
type groupExampleView struct {
	examples.Example // datos del ejemplo
	Enabled bool `json:"enabled"` // activo en la clase
}

// responde el catalogo completo marcando los activos de la clase
func (h *ClassesHandler) writeGroupExamples(w http.ResponseWriter, teacherID, groupID string) {
	ids, err := h.store.GroupExampleIDs(teacherID, groupID) // ejemplos activos
	if err != nil {
		writeStoreErr(w, err, "cargar los ejemplos")
		return
	}
	enabled := make(map[string]bool, len(ids)) // conjunto de activos
	for _, id := range ids {
		enabled[id] = true
	}
	out := []groupExampleView{} // catalogo con la marca
	for _, e := range examples.All() { // recorre el catalogo en orden
		out = append(out, groupExampleView{Example: e, Enabled: enabled[e.ID]})
	}
	writeJSON(w, http.StatusOK, out)
}

// GroupExamples maneja GET /api/teacher/groups/{id}/examples: el catálogo completo,
// con los ejemplos activos en la clase marcados.
func (h *ClassesHandler) GroupExamples(w http.ResponseWriter, r *http.Request) {
	h.writeGroupExamples(w, auth.UserFrom(r.Context()).ID, r.PathValue("id"))
}

// SetGroupExamples maneja PATCH /api/teacher/groups/{id}/examples: agrega o quita
// uno o varios ejemplos de la clase.
func (h *ClassesHandler) SetGroupExamples(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs     []string `json:"ids"` // ejemplos a cambiar
		Enabled bool     `json:"enabled"` // activar o desactivar
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if len(req.IDs) == 0 { // no se eligio ninguno
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: "elige al menos un ejemplo"})
		return
	}
	for _, id := range req.IDs {
		if !examples.Exists(id) { // id desconocido
			writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: "ese ejemplo no existe"})
			return
		}
	}
	teacher := auth.UserFrom(r.Context())
	if err := h.store.SetGroupExamples(teacher.ID, r.PathValue("id"), req.IDs, req.Enabled); err != nil { // guarda el cambio
		writeStoreErr(w, err, "cambiar los ejemplos")
		return
	}
	h.writeGroupExamples(w, teacher.ID, r.PathValue("id")) // responde el catalogo actualizado
}

// clase del estudiante con sus ejemplos
type learnerGroupView struct {
	ID         string             `json:"id"` // clase
	Name       string             `json:"name"` // nombre
	CourseName string             `json:"course_name"` // materia
	Examples   []examples.Example `json:"examples"` // ejemplos activos
}

// MyExamples maneja GET /api/student/examples: los ejemplos que los docentes dejaron
// en las clases del estudiante.
func (h *ClassesHandler) MyExamples(w http.ResponseWriter, r *http.Request) {
	groups, err := h.store.LearnerExamples(auth.UserFrom(r.Context()).ID) // clases con sus ids de ejemplos
	if err != nil {
		writeStoreErr(w, err, "cargar los ejemplos")
		return
	}
	out := make([]learnerGroupView, len(groups))
	for i, g := range groups {
		out[i] = learnerGroupView{ID: g.ID, Name: g.Name, CourseName: g.CourseName, Examples: examples.Filter(g.ExampleIDs)} // cambia los ids por los ejemplos completos
	}
	writeJSON(w, http.StatusOK, out)
}
