package model

// FeedbackRequest is the JSON body for the feedback endpoint.
//
// The execution fields describe the last compilation of exactly this code;
// the frontend leaves Compiled=false when the code changed since then.
type FeedbackRequest struct {
	Mode string `json:"mode"` // "formal" (por defecto) o "informal"
	AssignmentID string `json:"assignment_id"` // taller elegido (opcional): su enunciado da contexto a la IA
	GroupID string `json:"group_id,omitempty"` // clase elegida: su curso elige los documentos de la materia
	Course string `json:"-"` // nombre del curso, resuelto por el servidor
	Code string `json:"code"` // codigo del estudiante
	Compiled bool `json:"compiled"` // el codigo se compilo tal como esta
	Success bool `json:"success"` // la compilacion funciono
	CompilerOutput string `json:"compiler_output"` // mensajes de g++
	Stdin string `json:"stdin"` // entrada que se le dio al programa
	ProgramOutput string `json:"program_output"` // lo que imprimio el programa
	ExitCode int `json:"exit_code"` // codigo de salida del programa
	RunError string `json:"run_error"` // error al ejecutar
	Tests []TestResult `json:"tests,omitempty"` // resultados de los casos de prueba
	ExerciseID string `json:"exercise_id,omitempty"` // ejercicio de practica si aplica
	Level int `json:"level,omitempty"` // nivel de la pista pedida
	Previous []string `json:"previous,omitempty"` // pistas que ya se le dieron
}

// FeedbackResult holds the AI-generated pedagogical feedback.
type FeedbackResult struct {
	Feedback string `json:"feedback"` // texto de la retroalimentacion
	Model string `json:"model"` // modelo que la genero
	TimeMs int64 `json:"time_ms"` // cuanto tardo en milisegundos
	Error string `json:"error,omitempty"` // error si fallo
}
