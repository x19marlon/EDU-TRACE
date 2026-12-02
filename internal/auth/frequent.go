package auth

import (
	"sort"
	"time"
 
	"github.com/marlon/edu-trace/internal/cpperrors"
)

// limites del reporte de errores frecuentes
const (
	maxFrequentErrors = 12 // errores que se muestran por tipo
	maxHardTests = 10 // casos dificiles que se muestran
	maxExampleAssignments = 3 // talleres de ejemplo por error
)

// un error que se repite en la clase
type FrequentError struct {
	Message string `json:"message"` // mensaje normalizado
	Explanation string `json:"explanation,omitempty"` // explicacion en español
	Count int `json:"count"` // veces que aparecio
	Students int `json:"students"` // estudiantes distintos que lo tuvieron
	LastAt time.Time `json:"last_at"` // ultima vez
	Assignments []string `json:"assignments"` // talleres donde aparecio
}

// caso de prueba que a muchos les cuesta pasar
type HardTest struct {
	Assignment string `json:"assignment"` // taller
	Test string `json:"test"` // nombre del caso
	Hidden bool `json:"hidden"` // caso oculto
	Students int `json:"students"` // estudiantes que lo intentaron
	NotPassing int `json:"not_passing"` // estudiantes que en su ultimo intento no lo pasan
	Failures int `json:"failures"` // fallos totales
	Runs int `json:"runs"` // ejecuciones totales
}

// reporte de errores frecuentes de una clase o materia
type ErrorReport struct {
	Scope string `json:"scope"` // clase o materia
	Groups int `json:"groups"` // clases incluidas
	Analyzed int `json:"analyzed"` // entregas e intentos revisados
	StudentsWithErrors int `json:"students_with_errors"` // estudiantes con al menos un error
	Compile []FrequentError `json:"compile"` // errores de compilacion
	Runtime []FrequentError `json:"runtime"` // errores al ejecutar
	Tests []HardTest `json:"tests"` // casos dificiles
}

// acumulador de un error mientras se recorren las entregas
type errorBucket struct {
	FrequentError // datos que se muestran
	students map[string]bool // estudiantes distintos
	assignments map[string]bool // talleres ya agregados
}

// suma una aparicion de un error
func addToBucket(buckets map[string]*errorBucket, key, explanation, student, assignment string, at time.Time) {
	b, ok := buckets[key] // busca el acumulador del error
	if !ok { // primera vez que aparece
		b = &errorBucket{FrequentError: FrequentError{Message: key, Explanation: explanation, Assignments: []string{}},
			students: map[string]bool{}, assignments: map[string]bool{}}
		buckets[key] = b
	}
	b.Count++ // una aparicion mas
	b.students[student] = true // cuenta al estudiante una sola vez
	if at.After(b.LastAt) { // actualiza la ultima vez
		b.LastAt = at
	}
	if assignment != "" && !b.assignments[assignment] && len(b.Assignments) < maxExampleAssignments { // guarda hasta 3 talleres de ejemplo
		b.assignments[assignment] = true
		b.Assignments = append(b.Assignments, assignment)
	}
}

// ordena los errores por estudiantes afectados y luego por veces
func rankBuckets(buckets map[string]*errorBucket) []FrequentError {
	out := make([]FrequentError, 0, len(buckets))
	for _, b := range buckets {
		b.Students = len(b.students) // estudiantes distintos
		out = append(out, b.FrequentError)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Students != out[j].Students { // primero los que afectan a mas estudiantes
			return out[i].Students > out[j].Students
		}
		if out[i].Count != out[j].Count { // luego los que mas se repiten
			return out[i].Count > out[j].Count
		}
		return out[i].Message < out[j].Message // desempate alfabetico
	})
	if len(out) > maxFrequentErrors { // solo los primeros
		out = out[:maxFrequentErrors]
	}
	return out
}

// clases que entran en el reporte, la clase sola o toda su materia
func (s *Store) reportGroups(teacherID, groupID string, wholeCourse bool) ([]string, error) {
	g, err := s.ownedGroup(s.db, teacherID, groupID) // la clase debe ser del profesor
	if err != nil {
		return nil, err
	}
	if !wholeCourse { // solo la clase
		return []string{groupID}, nil
	}
	return queryIDs(s.db, `SELECT id FROM class_groups WHERE course_id = ?`, g.CourseID) // todas las clases de la materia
}

// arma el reporte de errores de compilacion, de ejecucion y casos dificiles
func (s *Store) FrequentErrors(teacherID, groupID string, wholeCourse bool) (*ErrorReport, error) {
	groups, err := s.reportGroups(teacherID, groupID, wholeCourse) // clases incluidas
	if err != nil {
		return nil, err
	}
	report := &ErrorReport{Scope: "clase", Groups: len(groups), Compile: []FrequentError{}, Runtime: []FrequentError{}, Tests: []HardTest{}}
	if wholeCourse { // reporte de la materia
		report.Scope = "materia"
	}
	args, ph := inArgs(groups) // argumentos del IN
	rows, err := s.db.Query(`SELECT s.student_id, s.created_at, s.success, s.error_summary, s.run_error, s.exit_code, COALESCE(a.title, '')
		FROM submissions s LEFT JOIN assignments a ON a.id = s.assignment_id
		WHERE s.group_id IN (`+ph+`)`, args...)
	if err != nil {
		return nil, err
	}
	compile, runtime := map[string]*errorBucket{}, map[string]*errorBucket{} // acumuladores por tipo
	withErrors := map[string]bool{} // estudiantes con algun error
	for rows.Next() {
		var student, created, summary, runErr, title string
		var success bool
		var exit int
		if err := rows.Scan(&student, &created, &success, &summary, &runErr, &exit, &title); err != nil {
			rows.Close()
			return nil, err
		}
		report.Analyzed++ // una entrega mas revisada
		at := parseTime(created) // fecha de la entrega
		switch {
		case !success && summary != "": // no compilo
			msg := cpperrors.NormalizeError(summary) // agrupa errores iguales sin importar los nombres
			addToBucket(compile, msg, cpperrors.ExplainError(msg), student, title, at)
			withErrors[student] = true
		case success && (runErr != "" || exit != 0): // compilo pero fallo al ejecutar
			msg, explanation := cpperrors.DescribeRuntime(runErr, exit)
			addToBucket(runtime, msg, explanation, student, title, at)
			withErrors[student] = true
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	report.Compile, report.Runtime, report.StudentsWithErrors = rankBuckets(compile), rankBuckets(runtime), len(withErrors) // ordena y cuenta
	if report.Tests, err = s.hardTests(args, ph); err != nil { // casos dificiles
		return nil, err
	}
	return report, nil
}

// casos de prueba que mas fallan en las clases dadas
func (s *Store) hardTests(args []any, ph string) ([]HardTest, error) {
	rows, err := s.db.Query(`SELECT t.id, t.name, t.hidden, a.title, s.student_id, st.passed
		FROM submission_tests st
		JOIN submissions s ON s.id = st.submission_id
		JOIN assignment_tests t ON t.id = st.test_id
		JOIN assignments a ON a.id = t.assignment_id
		WHERE s.group_id IN (`+ph+`) ORDER BY s.created_at`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type acc struct { // acumulador de un caso
		HardTest
		latest map[string]bool // ultimo resultado de cada estudiante
	}
	tests := map[string]*acc{} // acumulador por caso
	var order []string // orden en que aparecen los casos
	for rows.Next() {
		var id, name, title, student string
		var hidden, passed bool
		if err := rows.Scan(&id, &name, &hidden, &title, &student, &passed); err != nil {
			return nil, err
		}
		t, ok := tests[id] // busca el acumulador
		if !ok { // primera vez
			t = &acc{HardTest: HardTest{Assignment: title, Test: name, Hidden: hidden}, latest: map[string]bool{}}
			tests[id] = t
			order = append(order, id)
		}
		t.Runs++ // una ejecucion mas
		if !passed { // fallo
			t.Failures++
		}
		t.latest[student] = passed // como van en orden de fecha queda el ultimo
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := []HardTest{} // casos con algun fallo
	for _, id := range order {
		t := tests[id]
		t.Students = len(t.latest) // estudiantes que lo intentaron
		for _, ok := range t.latest { // cuenta quienes aun no lo pasan
			if !ok {
				t.NotPassing++
			}
		}
		if t.Failures > 0 { // solo los que alguna vez fallaron
			out = append(out, t.HardTest)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].NotPassing != out[j].NotPassing { // primero los que mas estudiantes no pasan
			return out[i].NotPassing > out[j].NotPassing
		}
		return out[i].Failures > out[j].Failures // luego los que mas fallos tienen
	})
	if len(out) > maxHardTests { // solo los primeros
		out = out[:maxHardTests]
	}
	return out, nil
}
