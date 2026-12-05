package handler

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"github.com/marlon/edu-trace/internal/auth"
	"github.com/marlon/edu-trace/internal/cpperrors"
	"github.com/marlon/edu-trace/internal/model"
	"github.com/marlon/edu-trace/internal/practice"
)

const (
	maxCodeSize = 50 * 1024 // limita el tamaño del codigo fuente enviado
	maxStdinSize = 64 * 1024 // limita los datos de salida estandar
)

// CompileHandler handles POST /api/compile requests.
type CompileHandler struct {
	compiler Runner // instancia del compilador
	store *auth.Store // capa de almacenamiento 
}

// NewCompileHandler inicializa una instancia de manejador de compilador 
func NewCompileHandler(c Runner, store *auth.Store) *CompileHandler {
	return &CompileHandler{compiler: c, store: store} // inyeccion de dependencias donde el controlador HTTP recibe desde afuera el compilador y conexion a DB
}

// punto de entrada HTTP para el POST
func (h *CompileHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req model.CompileRequest

	r.Body = http.MaxBytesReader(w, r.Body, 2*(maxCodeSize+maxStdinSize)) // limita el tamaño del HTTP
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil { // decodifica el cuerpo de la solicitud en la estructura CompileRequest
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{
			Error: "cuerpo de solicitud inválido",
			Details: err.Error(),
		})
		return
	}
	// verifica que el código no esté vacío
	if len(req.Code) == 0 {
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{
			Error: "codigo fuente vacío",
		})
		return
	}

	// que no supere el codigo los 50KB
	if len(req.Code) > maxCodeSize {
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{
			Error: "codigo excede tamaño maximo (50 KB)",
		})
		return
	}

	// verifica que los datos de entrada no excedan el límite de 64KB
	if len(req.Stdin) > maxStdinSize {
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{
			Error: "entrada excede el tamaño máximo (64 KB)",
		})
		return
	}

	// usuario autenticado desde el contexto
	user := auth.UserFrom(r.Context())
	slog.Info("compile request received", "user_id", user.ID, "code_size", len(req.Code), "has_stdin", len(req.Stdin) > 0)
	h.store.RecordCompile(user.ID) // contabiliza el intento

	own, err := ownTests(req.OwnTests) // valida y transforma los casos de pruebas personalizados
	if err != nil {
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: "tus casos de prueba no son válidos por: " + err.Error()})
		return
	}
	var tests []model.TestCase
	exercise, isExercise := practice.Get(req.ExerciseID)
	enrolled := false
	// seleccion de los casos de prueba oficiales
	switch {
	case req.ExerciseID != "" && !isExercise: // ejercicio inexistente 404
		writeJSON(w, http.StatusNotFound, model.ErrorResponse{Error: "ese ejercicio no existe"})
		return
	case isExercise: // casos de pruebas predefinidos
		tests = exercise.Tests
	default: // verifica si el estudiante esta matriculado y si la tarea pertenece a ese grupo
		enrolled = user.IsLearner() && req.GroupID != "" && h.store.IsEnrolled(user.ID, req.GroupID)
		if !enrolled || (req.AssignmentID != "" && !h.store.AssignmentInGroup(req.AssignmentID, req.GroupID)) {
			req.AssignmentID = ""
		}
		if tests, err = h.store.TestsForRun(req.AssignmentID); err != nil { // carga los tests directamente de base de datos
			slog.Error("casos de prueba fallidos", "assignment_id", req.AssignmentID, "error", err)
		}
	}
	result := h.compiler.CompileAndTest(r.Context(), req.Code, req.Stdin, append(tests, own...)) // une casos oficiales con los propios del estudiante
	if result.Unavailable { // si no se pudo compilar por falta de cupo o servicio caido
		writeJSON(w, http.StatusServiceUnavailable, model.ErrorResponse{Error: result.Error})
		return
	}
	if enrolled { // usa una compilacion para todos los casos
		official := *result // copia de resultados
		official.Tests = result.Tests[:len(tests)] // excluye casos propios del estudiante
		h.saveAttempt(user, req, &official) // guarda la entrega evitando que un estudiante infle la nota de la  IA
	}
	if isExercise && user.IsLearner() { //cuantos casos oficiales aprobo
		passed := 0
		for _, t := range result.Tests[:len(tests)] {
			if t.Passed {
				passed++
			}
		}
		if err := h.store.RecordPractice(user.ID, exercise.ID, passed, len(tests)); err != nil { // guardado del avance
			slog.Error("guardar el resultado de la práctica", "user_id", user.ID, "exercise", exercise.ID, "error", err)
		}
	}
	result.Tests = model.PublicResults(result.Tests)// oculta detalles de los casos de prueba para que el estudiante no vea la salida de los tests oficiales
	writeJSON(w, http.StatusOK, result) // serializado de resultado final
}

func writeJSON(w http.ResponseWriter, status int, v any) { // funcion par serializar a JSON y escribir en la respuesta HTTP
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Error("failed to write JSON response", "error", err)
	}
}

// guarda en la base de datos el registro histórico de un intento de compilación/ejecución de un estudiante dentro de un curso, capturando tanto los metadatos de evaluación como el código y las salidas completas.
func (h *CompileHandler) saveAttempt(user *auth.User, req model.CompileRequest, result *model.CompileResult) {
	err := h.store.AddSubmission(&auth.Submission{
		SubmissionMeta: auth.SubmissionMeta{ // metadatos de la entrega
			Kind: auth.KindAttempt, // intento de prueba 
			GroupID: req.GroupID, // grupo al que pertenece la tarea
			AssignmentID: req.AssignmentID, // identificador de la tarea
			StudentID: user.ID, // identificador del estudiante
			Success: result.Success,
			RunError: result.Error,
			ExitCode: result.ExitCode,
			ErrorSummary: cpperrors.FirstError(result.CompilerOutput), // extrae el primer error de compilación para mostrarlo en el historial de entregas
		},
		//  todo lo que ocurrio en la entrega y los resultados de los casos de prueba 
		Code: req.Code,
		Stdin: req.Stdin,
		CompilerOutput: result.CompilerOutput,
		ProgramOutput: result.ProgramOutput,
		Tests: result.Tests,
	})
	if err != nil && !errors.Is(err, auth.ErrDuplicateAttempt) && !errors.Is(err, auth.ErrCourseClosed) { // manejo de duplicados y cursos cerrados
		slog.Error("Guardar intento fallido por duplicado o curso cerrado", "user_id", user.ID, "error", err)
	}
}
