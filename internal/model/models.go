package model

// CompileRequest is the JSON body sent by the frontend.
type CompileRequest struct {
	Code string `json:"code"` // codigo fuente C++
	Stdin string `json:"stdin"` // entrada estandar del programa
	// Clase y taller elegidos por el estudiante: si está inscrito, la compilación
	// se guarda como intento para que su profesor vea el proceso.
	GroupID string `json:"group_id"`
	AssignmentID string `json:"assignment_id"`
	ExerciseID string `json:"exercise_id,omitempty"` // ejercicio de practica si aplica
	OwnTests []TestCase `json:"own_tests,omitempty"` // casos de prueba creados por el estudiante
}

// explicacion en español de un error de compilacion o ejecucion
type ErrorExplanation struct {
	Line int `json:"line,omitempty"` // linea donde esta el error
	Message string `json:"message"` // mensaje original
	Explanation string `json:"explanation"` // que significa el error
}

// CompileResult holds the outcome of compiling and running C++ code.
type CompileResult struct {
	Success bool `json:"success"` // el codigo compilo
	CompilerOutput string `json:"compiler_output"` // mensajes de g++
	ProgramOutput string `json:"program_output"` // lo que imprimio el programa
	ExitCode int `json:"exit_code"` // codigo de salida
	CompileTimeMs int64 `json:"compile_time_ms"` // tiempo de compilacion
	RunTimeMs int64 `json:"run_time_ms"` // tiempo de ejecucion
	Error string `json:"error,omitempty"` // error al ejecutar
	Unavailable bool `json:"unavailable,omitempty"` // no se pudo compilar por falta de cupo o servicio caido
	Tests []TestResult `json:"tests,omitempty"` // resultado de cada caso de prueba
	Explanations []ErrorExplanation `json:"explanations,omitempty"` // explicaciones de los errores
}

// formas de comparar la salida esperada con la real
const (
	MatchContains = "contiene" // la salida debe contener lo esperado
	MatchExact = "exacta" // la salida debe ser igual a lo esperado
)

// caso de prueba de un taller o ejercicio
type TestCase struct {
	ID string `json:"id"` // identificador del caso
	Name string `json:"name"` // nombre visible
	Stdin string `json:"stdin"` // entrada que recibe el programa
	Expected string `json:"expected"` // salida esperada
	Match string `json:"match"` // forma de comparar
	Hidden bool `json:"hidden"` // el estudiante no ve los detalles
	Own bool `json:"own,omitempty"` // caso creado por el estudiante
}

// resultado de correr un caso de prueba
type TestResult struct {
	TestID string `json:"test_id"` // caso al que corresponde
	Name string `json:"name"` // nombre del caso
	Hidden bool `json:"hidden"` // caso oculto
	Passed bool `json:"passed"` // paso el caso
	Stdin string `json:"stdin,omitempty"` // entrada usada
	Expected string `json:"expected,omitempty"` // salida esperada
	Output string `json:"output,omitempty"` // salida real
	Error string `json:"error,omitempty"` // error al ejecutar
	Own bool `json:"own,omitempty"` // caso propio del estudiante
}

// version del resultado que puede ver el estudiante, oculta los datos de los casos ocultos
func (r TestResult) Public() TestResult {
	if !r.Hidden { // los casos visibles se muestran completos
		return r
	}
	return TestResult{TestID: r.TestID, Name: r.Name, Hidden: true, Passed: r.Passed} // de los ocultos solo se dice si paso
}

// aplica Public a una lista de resultados
func PublicResults(results []TestResult) []TestResult {
	out := make([]TestResult, len(results)) // lista nueva del mismo tamaño
	for i, r := range results {
		out[i] = r.Public()
	}
	return out
}

// ErrorResponse is returned for client or server errors.
type ErrorResponse struct {
	Error string `json:"error"` // mensaje del error
	Details string `json:"details,omitempty"` // detalle tecnico opcional
}
