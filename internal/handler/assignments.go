package handler

import (
	"encoding/json"
	"errors"
	"github.com/marlon/edu-trace/internal/auth"
	"github.com/marlon/edu-trace/internal/model"
	"log/slog"
	"math"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// limites del formulario de talleres
const (
	maxAssignmentFiles = auth.MaxAssignmentFiles // adjuntos por taller
	maxAssignmentFileSize = 10 << 20 // 10 MB por archivo
	maxAssignmentUpload = 30 << 20 // 30 MB en total
	maxStatementLen = 20000 // caracteres del enunciado
	maxRubricLen = 5000 // caracteres de los criterios
	multipartMemoryLimit = 8 << 20 // lo que pase de 8 MB se guarda en disco temporal
	assignmentTitleMaxLen = 120 // largo maximo del titulo
	assignmentTitleMinLen = 2 // largo minimo del titulo
	assignmentStatementMin = 1 // el enunciado no puede ir vacio
)

// datos ya validados del formulario de un taller
type assignmentForm struct {
	title string // titulo
	statement string // enunciado
	rubric string // criterios en texto
	dueAt *time.Time // fecha limite
	policy auth.AssignmentPolicy // reglas de entrega
	files []*multipart.FileHeader // adjuntos nuevos
	tests []model.TestCase // casos de prueba
	hasTests bool // el formulario traia casos, aunque sea una lista vacia
	criteria []auth.Criterion // criterios con puntaje
	hasCriteria bool // el formulario traia criterios
}

// lee y valida el formulario multipart de un taller, si falla ya respondio el error
func parseAssignmentForm(w http.ResponseWriter, r *http.Request) (*assignmentForm, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, maxAssignmentUpload+1<<20) // limite total con 1 MB extra para los campos de texto
	if err := r.ParseMultipartForm(multipartMemoryLimit); err != nil { // lee el formulario
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) { // supero el limite
			writeJSON(w, http.StatusRequestEntityTooLarge, model.ErrorResponse{Error: "los archivos superan el máximo de 30 MB por taller"})
			return nil, false
		}
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: "formulario inválido"})
		return nil, false
	}
	f := &assignmentForm{
		title: strings.TrimSpace(r.FormValue("title")),
		statement: strings.TrimSpace(r.FormValue("statement")),
		rubric: strings.TrimSpace(r.FormValue("rubric")),
		files: r.MultipartForm.File["files"],
	}
	fail := func(status int, msg string) (*assignmentForm, bool) { // borra los temporales y responde el error
		r.MultipartForm.RemoveAll()
		writeJSON(w, status, model.ErrorResponse{Error: msg})
		return nil, false
	}
	if n := utf8.RuneCountInString(f.title); n < assignmentTitleMinLen || n > assignmentTitleMaxLen { // largo del titulo
		return fail(http.StatusBadRequest, "el título debe tener entre 2 y 120 caracteres")
	}
	if n := utf8.RuneCountInString(f.statement); n < assignmentStatementMin || n > maxStatementLen { // largo del enunciado
		return fail(http.StatusBadRequest, "escribe el enunciado (máximo 20.000 caracteres)")
	}
	if utf8.RuneCountInString(f.rubric) > maxRubricLen { // largo de los criterios
		return fail(http.StatusBadRequest, "los criterios de evaluacion superan los 5000 caracteres")
	}
	if v := strings.TrimSpace(r.FormValue("due_at")); v != "" { // fecha limite opcional
		t, err := time.Parse(time.RFC3339, v) // formato ISO con zona horaria
		if err != nil {
			return fail(http.StatusBadRequest, "fecha límite inválida")
		}
		t = t.UTC() // se guarda en UTC
		f.dueAt = &t
	}
	f.policy.AllowLate = r.FormValue("allow_late") != "false" // por defecto acepta tardias
	f.policy.Evaluation = r.FormValue("evaluation") == "true" // modo evaluacion
	if v := strings.TrimSpace(r.FormValue("late_until")); v != "" { // cierre de tardias opcional
		t, err := time.Parse(time.RFC3339, v) // formato ISO
		if err != nil {
			return fail(http.StatusBadRequest, "fecha de cierre de entregas tardías inválida")
		}
		t = t.UTC() // en UTC
		f.policy.LateUntil = &t
	}
	if v := strings.TrimSpace(strings.Replace(r.FormValue("late_penalty"), ",", ".", 1)); v != "" { // acepta coma o punto decimal
		p, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return fail(http.StatusBadRequest, "penalización por día inválida")
		}
		p = math.Round(p*10) / 10 // un decimal
		f.policy.LatePenalty = &p
	}
	if _, ok := r.MultipartForm.Value["tests"]; ok { // casos en JSON
		var raw []model.TestCase
		if err := json.Unmarshal([]byte(r.FormValue("tests")), &raw); err != nil {
			return fail(http.StatusBadRequest, "los casos de prueba no son válidos")
		}
		tests, err := auth.NormalizeTests(raw) // valida los casos
		if err != nil {
			return fail(http.StatusBadRequest, err.Error())
		}
		f.tests, f.hasTests = tests, true
	}
	if _, ok := r.MultipartForm.Value["criteria"]; ok { // criterios en JSON
		var raw []auth.Criterion
		if err := json.Unmarshal([]byte(r.FormValue("criteria")), &raw); err != nil {
			return fail(http.StatusBadRequest, "los criterios de evaluación no son válidos")
		}
		criteria, err := auth.NormalizeCriteria(raw) // valida los criterios
		if err != nil {
			return fail(http.StatusBadRequest, err.Error())
		}
		f.criteria, f.hasCriteria = criteria, true
	}
	if len(f.files) > maxAssignmentFiles { // demasiados archivos
		return fail(http.StatusBadRequest, "máximo 10 archivos por taller")
	}
	for _, fh := range f.files {
		if fh.Size > maxAssignmentFileSize { // archivo muy grande
			return fail(http.StatusBadRequest, "«"+fh.Filename+"» supera el máximo de 10 MB")
		}
	}
	return f, true
}

// abre los archivos subidos y devuelve una funcion para cerrarlos
func openUploads(w http.ResponseWriter, headers []*multipart.FileHeader) ([]auth.FileUpload, func(), bool) {
	var opened []multipart.File // archivos abiertos
	closeAll := func() { // cierra todos
		for _, f := range opened {
			f.Close()
		}
	}
	uploads := make([]auth.FileUpload, 0, len(headers))
	for _, fh := range headers {
		f, err := fh.Open() // abre el archivo
		if err != nil { // no se pudo abrir, cierra los anteriores
			closeAll()
			writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: "no se pudo leer «" + fh.Filename + "»"})
			return nil, nil, false
		}
		opened = append(opened, f)
		uploads = append(uploads, auth.FileUpload{Name: fh.Filename, ContentType: fh.Header.Get("Content-Type"), Body: f}) // datos para guardarlo
	}
	return uploads, closeAll, true
}

// POST para crear un taller con adjuntos, casos y criterios
func (h *ClassesHandler) CreateAssignment(w http.ResponseWriter, r *http.Request) {
	form, ok := parseAssignmentForm(w, r) // lee y valida
	if !ok {
		return
	}
	defer r.MultipartForm.RemoveAll() // borra los temporales al terminar
	uploads, closeAll, ok := openUploads(w, form.files) // abre los adjuntos
	if !ok {
		return
	}
	defer closeAll() // los cierra al terminar

	user := auth.UserFrom(r.Context())
	a, err := h.store.CreateAssignment(user.ID, r.PathValue("id"), form.title, form.statement, form.rubric, form.dueAt, form.policy, uploads) // crea el taller
	if errors.Is(err, auth.ErrInvalidDeadline) { // reglas de entrega invalidas
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: err.Error()})
		return
	}
	if err != nil {
		writeStoreErr(w, err, "crear el taller")
		return
	}
	if len(form.tests) > 0 { // guarda los casos
		if a.Tests, err = h.store.SetAssignmentTests(user.ID, a.ID, form.tests); err != nil {
			writeStoreErr(w, err, "guardar los casos de prueba")
			return
		}
	}
	if len(form.criteria) > 0 { // guarda los criterios
		if a.Criteria, err = h.store.SetAssignmentCriteria(user.ID, a.ID, form.criteria); err != nil {
			writeStoreErr(w, err, "guardar los criterios")
			return
		}
	}
	slog.Info("assignment created", "user_id", user.ID, "group_id", a.GroupID, "assignment_id", a.ID, "files", len(a.Files), "tests", len(a.Tests))
	writeJSON(w, http.StatusCreated, a)
}

// PUT para editar un taller
func (h *ClassesHandler) UpdateAssignment(w http.ResponseWriter, r *http.Request) {
	form, ok := parseAssignmentForm(w, r) // lee y valida
	if !ok {
		return
	}
	defer r.MultipartForm.RemoveAll() // borra los temporales
	uploads, closeAll, ok := openUploads(w, form.files) // abre los adjuntos nuevos
	if !ok {
		return
	}
	defer closeAll() // los cierra al terminar

	user := auth.UserFrom(r.Context())
	a, err := h.store.UpdateAssignment(user.ID, r.PathValue("id"), form.title, form.statement, form.rubric, form.dueAt,
		form.policy, r.MultipartForm.Value["remove_files"], uploads) // remove_files son los adjuntos a quitar
	if errors.Is(err, auth.ErrTooManyFiles) || errors.Is(err, auth.ErrInvalidDeadline) { // errores de validacion
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: err.Error()})
		return
	}
	if err != nil {
		writeStoreErr(w, err, "guardar el taller")
		return
	}
	if form.hasTests { // solo cambia los casos si se enviaron
		if a.Tests, err = h.store.SetAssignmentTests(user.ID, a.ID, form.tests); err != nil {
			writeStoreErr(w, err, "guardar los casos de prueba")
			return
		}
	}
	if form.hasCriteria { // solo cambia los criterios si se enviaron
		if a.Criteria, err = h.store.SetAssignmentCriteria(user.ID, a.ID, form.criteria); err != nil {
			writeStoreErr(w, err, "guardar los criterios")
			return
		}
	}
	slog.Info("assignment updated", "user_id", user.ID, "assignment_id", a.ID, "files", len(a.Files), "tests", len(a.Tests))
	writeJSON(w, http.StatusOK, a)
}

// DELETE de un taller
func (h *ClassesHandler) DeleteAssignment(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFrom(r.Context())
	if err := h.store.DeleteAssignment(user.ID, r.PathValue("id")); err != nil {
		writeStoreErr(w, err, "eliminar el taller")
		return
	}
	slog.Info("assignment deleted", "user_id", user.ID, "assignment_id", r.PathValue("id"))
	w.WriteHeader(http.StatusNoContent) // 204 sin cuerpo
}

// GET de los talleres de una clase del profesor
func (h *ClassesHandler) GroupAssignments(w http.ResponseWriter, r *http.Request) {
	list, err := h.store.GroupAssignments(auth.UserFrom(r.Context()).ID, r.PathValue("id"))
	if err != nil {
		writeStoreErr(w, err, "cargar los talleres")
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// GET de los talleres del estudiante
func (h *ClassesHandler) MyAssignments(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, h.store.StudentAssignments(auth.UserFrom(r.Context()).ID))
}

// GET para descargar un adjunto de un taller
func (h *ClassesHandler) AssignmentFile(w http.ResponseWriter, r *http.Request) {
	path, meta, err := h.store.AssignmentFilePath(auth.UserFrom(r.Context()), r.PathValue("id"), r.PathValue("file")) // revisa el permiso y busca la ruta
	if err != nil {
		writeStoreErr(w, err, "descargar el archivo")
		return
	}
	f, err := os.Open(path) // abre el archivo
	if err != nil {
		writeStoreErr(w, err, "descargar el archivo")
		return
	}
	defer f.Close()
	st, err := f.Stat() // fecha de modificacion para la cache
	if err != nil {
		writeStoreErr(w, err, "descargar el archivo")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream") // se trata como binario para que el navegador no lo ejecute
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox") // aunque se abra no puede ejecutar nada
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": meta.Name})) // se descarga con su nombre original
	http.ServeContent(w, r, "", st.ModTime(), f) // envia el archivo con soporte de rangos y cache
}
