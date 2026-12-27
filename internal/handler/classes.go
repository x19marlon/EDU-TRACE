package handler

import (
	"errors"
	"github.com/marlon/edu-trace/internal/auth"
	"github.com/marlon/edu-trace/internal/model"
	"github.com/marlon/edu-trace/internal/cpperrors"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

// ClassesHandler maneja las rutas HTTP relacionadas con materias y clases.
type ClassesHandler struct {
	store *auth.Store // conexion a la base de datos para acceder a materias, clases y envíos
	compiler Runner // servicio para compilar y ejecutar código final 
	joinLimits *auth.LoginLimiter // limita la cantidad de intentos de un estudiante para unirse a una clase con un timeout
	drafts *DraftQueue // cola de borradores para procesar envíos de estudiantes en segundo plano
}

// constructor de ClassesHandler, inyecta dependencias de almacenamiento, compilador y cola de borradores
func NewClassesHandler(store *auth.Store, comp Runner, drafts *DraftQueue) *ClassesHandler {
	return &ClassesHandler{
		store: store,
		compiler: comp,
		joinLimits: store.NewLimiter("unirse", 10, 15*time.Minute), // maximo 10 intentos de unirse a una clase en 15 minutos
		drafts: drafts,
	}
}

func validName(w http.ResponseWriter, name, what string) (string, bool) { // valida que el nombre de la materia o clase tenga entre 2 y 80 caracteres
	name = strings.TrimSpace(name) // elimina espacios en blanco al inicio y al final
	if n := utf8.RuneCountInString(name); n < 2 || n > 80 { // valida que el nombre tenga entre 2 y 80 caracteres incluido ñ o caracteres especiales
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: "el nombre de la " + what + " debe tener entre 2 y 80 caracteres"}) // devuelve un error HTTP 400 si el nombre no cumple con los requisitos
		return "", false
	}
	return name, true
}

// centraliza el manejo de errores de la base de datos y devuelve un error HTTP adecuado según el tipo de error
func writeStoreErr(w http.ResponseWriter, err error, action string) {
	switch {
	case errors.Is(err, auth.ErrNotFound): // tarea, materia o clase no encontrada
		writeJSON(w, http.StatusNotFound, model.ErrorResponse{Error: "no encontrado"})
	case errors.Is(err, auth.ErrNotEnrolled): // estudiante no inscrito en la clase o acceso no autorizado
		writeJSON(w, http.StatusForbidden, model.ErrorResponse{Error: err.Error()})
	case errors.Is(err, auth.ErrCourseClosed), errors.Is(err, auth.ErrMonitorOfCourse), errors.Is(err, auth.ErrStudentOfCourse): // errores de reglas de negocio, como curso cerrado o estudiante/monitor no autorizado
		writeJSON(w, http.StatusConflict, model.ErrorResponse{Error: err.Error()})
	default: // error inesperado, registra el error y devuelve un error HTTP 500
		slog.Error(action+" failed", "error", err)
		writeJSON(w, http.StatusInternalServerError, model.ErrorResponse{Error: "no se pudo " + action})
	}
}

// controlador HTTP que obtiene la lista de materias de un profesor autenticado
func (h *ClassesHandler) Courses(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, h.store.TeacherCourses(auth.UserFrom(r.Context()).ID))
}

// creacion de una nueva materia por parte de un profesor autenticado
func (h *ClassesHandler) CreateCourse(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	} 
	if !decodeJSON(w, r, &req) { // decodifica el cuerpo de la solicitud JSON en la estructura req, si falla devuelve un error HTTP 400
		return
	}
	name, ok := validName(w, req.Name, "materia") // valida el nombre de la materia, si no es válido devuelve un error HTTP 400
	if !ok {
		return
	}
	c, err := h.store.CreateCourse(auth.UserFrom(r.Context()).ID, name) // crea la materia en la base de datos, asociada al profesor autenticado
	if err != nil {
		writeStoreErr(w, err, "crear la materia") // delega el manejo de errores a writeStoreErr, que devuelve un error HTTP adecuado según el tipo de error
		return
	}
	writeJSON(w, http.StatusCreated, c) // objeto creado JSON con la información de la materia creada, devuelve un código HTTP 201
}

// controlador HTTP que crea un grupo o seccion dentro de una materia existente, por parte de un profesor autenticado
func (h *ClassesHandler) CreateGroup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	name, ok := validName(w, req.Name, "clase") // decodificacion de JSON y validacion del nombre de la clase, si no es válido devuelve un error HTTP 400
	if !ok {
		return
	}
	g, err := h.store.CreateGroup(auth.UserFrom(r.Context()).ID, r.PathValue("id"), name) // crea un grupo dentro de la materia especificada por el ID en la ruta, asociada al profesor autenticado
	if err != nil {
		writeStoreErr(w, err, "crear la clase") // manejo de errores de la base de datos, devuelve un error HTTP adecuado según el tipo de error
		return
	}
	writeJSON(w, http.StatusCreated, g)
}

// obtiene  y devuelve en JSON los detalles de una clase o grupo especifico para el profesor verificando que le pertenezca
func (h *ClassesHandler) Group(w http.ResponseWriter, r *http.Request) {
	g, err := h.store.GroupForTeacher(auth.UserFrom(r.Context()).ID, r.PathValue("id")) // verifica que la clase especificada por el ID en la ruta pertenece al profesor autenticado y obtiene sus detalles
	if err != nil {
		writeStoreErr(w, err, "cargar la clase") // manejo de errores de la base de datos, devuelve un error HTTP adecuado según el tipo de error
		return
	}
	writeJSON(w, http.StatusOK, g) // escritura del JSON 
}

// listado resumido de los envios de un grupo especifico
func (h *ClassesHandler) GroupSubmissions(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query() // extrae los parámetros de consulta de la URL, como el ID del estudiante y el tipo de envío
	subs, err := h.store.GroupSubmissions(auth.UserFrom(r.Context()).ID, r.PathValue("id"), q.Get("student"), q.Get("kind")) // query a la base de datos para obtener los envíos del grupo especificado por el ID en la ruta, filtrando por estudiante y tipo de envío si se proporcionan
	if err != nil {
		writeStoreErr(w, err, "cargar los envíos") // manejo de errores de la base de datos, devuelve un error HTTP adecuado según el tipo de error
		return
	}
	writeJSON(w, http.StatusOK, submissionItems(h.store, subs, true)) // escritura JSON con tablas
}

// carga la vista detallada de un envío especifico de un estudiante, incluyendo retroalimentación del monitor, anotaciones y preguntas asociadas
func (h *ClassesHandler) Submission(w http.ResponseWriter, r *http.Request) {
	sub, err := h.store.SubmissionForTeacher(auth.UserFrom(r.Context()).ID, r.PathValue("id")) // verifica que el envío especificado por el ID en la ruta pertenece al profesor autenticado y obtiene sus detalles
	if err != nil {
		writeStoreErr(w, err, "cargar el envío")
		return
	}
	user := auth.UserFrom(r.Context())
	writeJSON(w, http.StatusOK, submissionView{Submission: sub, MonitorFeedback: h.store.MonitorFeedbackFor(sub.ID), Annotations: h.store.AnnotationsFor(user, sub.ID), Questions: h.store.QuestionsFor(sub.ID)}) // agrupacion en una sola respuesta JSON de la informacion del envio, retroalimentacion del monitor, anotaciones y preguntas asociadas
}

// obtiene la lista de clases a las que pertenece un estudiante autenticado
func (h *ClassesHandler) MyGroups(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, h.store.StudentGroups(auth.UserFrom(r.Context()).ID)) // escritura JSON con la lista de clases a las que pertenece el estudiante autenticado
}

// permite a un estudiante autenticado unirse a una clase usando un código de acceso único
func (h *ClassesHandler) Join(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code string `json:"code"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	user := auth.UserFrom(r.Context())

	if h.joinLimits.Blocked(user.ID) { // proteccion conta fuerza bruta, bloquea al estudiante si excede el limite de intentos de unirse a una clase en un periodo de tiempo
		writeJSON(w, http.StatusTooManyRequests, model.ErrorResponse{Error: "demasiados intentos, espera unos minutos"})
		return
	}
	g, err := h.store.JoinGroup(user.ID, req.Code) // metodo para que el estudiante se una a la clase usando el código de acceso, si es válido se registra la inscripción en la base de datos
	if errors.Is(err, auth.ErrInvalidCode) { // si el código de acceso es inválido, registra el intento fallido y devuelve un error HTTP 404
		h.joinLimits.Fail(user.ID)
		writeJSON(w, http.StatusNotFound, model.ErrorResponse{Error: err.Error()})
		return
	}
	if err != nil {
		writeStoreErr(w, err, "unirte a la clase") // manejo de errores de la base de datos, devuelve un error HTTP adecuado según el tipo de error
		return
	}
	slog.Info("student joined group", "user_id", user.ID, "group_id", g.ID)
	writeJSON(w, http.StatusOK, g)
}

// recupera los ultimos 20 envíos de un estudiante autenticado, incluyendo el código fuente, la entrada estándar y la salida del programa
func (h *ClassesHandler) MySubmissions(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, h.store.StudentSubmissions(auth.UserFrom(r.Context()).ID, 20))
}

// Envio de un taller de forma formal por parte de un estudiante autenticado, con código fuente, entrada estándar y retroalimentación opcional de IA
func (h *ClassesHandler) Submit(w http.ResponseWriter, r *http.Request) {
	var req struct { // estructura para decodificar el JSON de la solicitud de envío
		GroupID string `json:"group_id"` // clase
		AssignmentID string `json:"assignment_id"` // taller
		Code string `json:"code"` // codigo
		Stdin string `json:"stdin"` // entrada
		AIFeedback string `json:"ai_feedback"` // retroalimentacion formal que vio
		AIFeedbackInformal string `json:"ai_feedback_informal"` // retroalimentacion informal que vio
	}

	if !decodeJSONLimit(w, r, &req, 2*(2*maxCodeSize+maxStdinSize+maxCodeSize)) { // limite con espacio para codigo, entrada y retroalimentaciones
		return
	}
	switch {
	case strings.TrimSpace(req.Code) == "":
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: "el código está vacío"}) // valida que el código fuente no esté vacío, si lo está devuelve un error HTTP 400
		return
	case len(req.Code) > maxCodeSize:
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: "el código supera el tamaño máximo (50 KB)"}) // valida que el código fuente no supere el tamaño máximo permitido, si lo hace devuelve un error HTTP 400
		return
	case len(req.Stdin) > maxStdinSize:
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: "la entrada supera el tamaño máximo (64 KB)"}) // valida que la entrada estándar no supere el tamaño máximo permitido, si lo hace devuelve un error HTTP 400
		return
	}
	req.AIFeedback = clip(req.AIFeedback, maxCodeSize) // verifica que la retroalimentación de IA no supere el tamaño máximo permitido, si lo hace se recorta a los primeros 50 KB
	req.AIFeedbackInformal = clip(req.AIFeedbackInformal, maxCodeSize) // verifica lo mismo

	user := auth.UserFrom(r.Context()) // estudiante autenticado
	if !h.store.IsEnrolled(user.ID, req.GroupID) { // debe estar inscrito en la clase
		writeJSON(w, http.StatusForbidden, model.ErrorResponse{Error: auth.ErrNotEnrolled.Error()})
		return
	}
	if req.AssignmentID != "" && !h.store.AssignmentInGroup(req.AssignmentID, req.GroupID) { // valida que el taller especificado por el ID en la solicitud pertenece a la clase especificada por el ID en la solicitud, si no es así devuelve un error HTTP 400
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: "ese taller no pertenece a la clase elegida"})
		return
	}

	tests, err := h.store.TestsForRun(req.AssignmentID) // casos de prueba asociados al taller especificado por el ID en la solicitud, si no se encuentra el taller devuelve un error HTTP 400
	if err != nil {
		writeStoreErr(w, err, "cargar los casos de prueba")
		return
	}
	result := h.compiler.CompileAndTest(r.Context(), req.Code, req.Stdin, tests) // compila y ejecuta el código fuente del estudiante con la entrada estándar y los casos de prueba, devuelve un resultado con éxito, errores de compilación, errores de ejecución y resultados de pruebas
	if result.Unavailable { // si no se pudo compilar por falta de cupo o servicio caido
		writeJSON(w, http.StatusServiceUnavailable, model.ErrorResponse{Error: "servicio temporalmente no disponible, inténtalo de nuevo más tarde"})
		return
	}
	h.store.RecordCompile(user.ID) // suma a sus estadisticas
	sub := &auth.Submission{ // entrega oficial con el resultado de la compilacion
		SubmissionMeta: auth.SubmissionMeta{
			GroupID: req.GroupID, // clase
			AssignmentID: req.AssignmentID, // taller
			StudentID: user.ID, // estudiante
			Success: result.Success, // compilo
			RunError: result.Error, // error al ejecutar
			ExitCode: result.ExitCode, // codigo de salida
			ErrorSummary: cpperrors.FirstError(result.CompilerOutput), // primer error para los errores frecuentes
		},
		Code: req.Code, // codigo
		Stdin: req.Stdin, // entrada
		CompilerOutput: result.CompilerOutput, // mensajes de g++
		ProgramOutput: result.ProgramOutput, // salida
		AIFeedback: req.AIFeedback, // lo que le dijo la IA
		AIFeedbackInf: req.AIFeedbackInformal, // version informal
		Tests: result.Tests, // resultados de los casos
	}
	if err := h.store.AddSubmission(sub); err != nil { // guarda y la pone en la cola de la IA
		var closed *auth.DeadlineError // error de plazo vencido
		if errors.As(err, &closed) { // paso la fecha limite
			writeJSON(w, http.StatusConflict, map[string]any{"error": closed.Error(), "closed_at": closed.ClosedAt})
			return
		}
		writeStoreErr(w, err, "guardar el envío")
		return
	}
	h.drafts.Wake() // despierta la cola para que la IA prepare la propuesta
	slog.Info("submission saved", "user_id", user.ID, "group_id", req.GroupID, "submission_id", sub.ID)
	writeJSON(w, http.StatusCreated, submittedView{SubmissionMeta: sub.SubmissionMeta, Tests: model.PublicResults(sub.Tests)}) // sin datos de los casos ocultos
}

// respuesta al enviar una entrega
type submittedView struct {
	auth.SubmissionMeta // datos de la entrega
	Tests []model.TestResult `json:"tests,omitempty"` // resultados publicos de los casos
}

// recorta un texto a max bytes sin cortar un caracter a la mitad
func clip(s string, max int) string {
	if len(s) <= max { // cabe
		return s
	}
	return strings.ToValidUTF8(s[:max], "")
}

// GET del historial completo del estudiante
func (h *ClassesHandler) MyHistory(w http.ResponseWriter, r *http.Request) {
	hist, err := h.store.History(auth.UserFrom(r.Context()).ID) // entregas e intentos
	if err != nil {
		writeStoreErr(w, err, "cargar tu historial")
		return
	}
	writeJSON(w, http.StatusOK, hist)
}

// GET de una entrega propia con marcas y preguntas
func (h *ClassesHandler) MySubmission(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFrom(r.Context())
	sub, err := h.store.OwnSubmission(user.ID, r.PathValue("id")) // solo si es suya
	if err != nil {
		writeStoreErr(w, err, "cargar la entrega")
		return
	}
	writeJSON(w, http.StatusOK, submissionView{Submission: sub, Annotations: h.store.AnnotationsFor(user, sub.ID), Questions: h.store.QuestionsFor(sub.ID)}) // une la entrega con lo que puede ver
}

// Performance maneja GET /api/teacher/groups/{id}/performance?assignment=: nota y
// esfuerzo de cada estudiante, con las categorías que explican cómo va y qué necesita.
func (h *ClassesHandler) Performance(w http.ResponseWriter, r *http.Request) {
	students, err := h.store.GroupPerformance(auth.UserFrom(r.Context()).ID, r.PathValue("id"), r.URL.Query().Get("assignment")) // rendimiento de cada estudiante, opcionalmente de un taller
	if err != nil {
		writeStoreErr(w, err, "calcular el rendimiento de la clase")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{ // datos y cortes para dibujar el grafico
		"students":    students, // estudiantes con su categoria
		"categories":  auth.PerformanceCategories, // descripcion de cada categoria
		"grade_cuts":  auth.PerformanceGradeCuts, // cortes de nota
		"effort_cuts": auth.PerformanceEffortCuts, // cortes de esfuerzo
	})
}
