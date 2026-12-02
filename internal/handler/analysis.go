package handler

import (
	"net/http"

	"github.com/marlon/edu-trace/internal/ai"
	"github.com/marlon/edu-trace/internal/auth"
)

// Registros (intentos + entregas) más recientes que se envían al modelo.
const analysisMaxEntries = 20

// AnalysisHandler genera para el profesor un análisis del proceso de un estudiante.
type AnalysisHandler struct {
	ollama Assistant // servicio de IA
	modelName string // nombre del modelo para la respuesta
	store *auth.Store // base de datos
}

// crea el manejador
func NewAnalysisHandler(ollama Assistant, modelName string, store *auth.Store) *AnalysisHandler {
	return &AnalysisHandler{ollama: ollama, modelName: modelName, store: store}
}

// ServeHTTP maneja POST /api/teacher/groups/{id}/students/{student}/analysis (SSE).
func (h *AnalysisHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	teacher := auth.UserFrom(r.Context()) // profesor que pide el analisis
	groupID := r.PathValue("id") // clase

	// Solo clases propias y estudiantes inscritos en ellas.
	_, subs, err := h.store.StudentProcess(teacher.ID, groupID, r.PathValue("student"), analysisMaxEntries) // ultimos 20 intentos y entregas
	if err != nil {
		writeStoreErr(w, err, "cargar el proceso del estudiante")
		return
	}
	assignments, err := h.store.GroupAssignments(teacher.ID, groupID) // talleres para poner su titulo
	if err != nil {
		writeStoreErr(w, err, "cargar los talleres")
		return
	}
	titles := map[string]string{} // titulo por id de taller
	for _, a := range assignments {
		titles[a.ID] = a.Title
	}

	// El nombre del estudiante no se envía al modelo: no hace falta para el análisis.
	entries := make([]ai.ProcessEntry, 0, len(subs)) // registros para la IA
	for _, s := range subs { // convierte cada entrega
		entries = append(entries, ai.ProcessEntry{
			When: s.CreatedAt,
			Official: !s.IsAttempt(), // oficial o intento
			AssignmentTitle: titles[s.AssignmentID], // titulo del taller
			Success: s.Success,
			RunError: s.RunError,
			ExitCode: s.ExitCode,
			CompilerOutput: s.CompilerOutput,
			Stdin: s.Stdin,
			ProgramOutput: s.ProgramOutput,
			Code: s.Code,
		})
	}

	stats := streamSSE(w, h.modelName, func(onToken, _ func(string)) error { // envia la respuesta por partes con SSE
		return h.ollama.StreamAnalysis(r.Context(), entries, h.store.GroupCourseName(groupID), onToken) // pide el analisis con los documentos de la materia
	})
	h.store.RecordAIRequest(stats.record(h.ollama, auth.AIKindAnalysis, groupID, teacher.Role)) // guarda la metrica
}
