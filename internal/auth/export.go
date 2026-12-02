package auth

import (
	"database/sql"
	"math"
	"sort"
	"time"
)

// planilla de notas de una clase para exportar en CSV
type GradeSheet struct {
	GroupName string // clase
	CourseName string // materia
	Assignments []Assignment // talleres en orden de creacion, son las columnas
	Rows []GradeRow // una fila por estudiante
}

// notas de un estudiante
type GradeRow struct {
	Name string // nombre
	Email string // email
	Grades map[string]*float64 // nota por id de taller
	Average *float64 // promedio de las notas que tiene
}

// una revision devuelta para el CSV de revisiones
type ReviewExport struct {
	StudentName string // estudiante
	Email string // email del estudiante
	Assignment string // taller
	SubmittedAt time.Time // fecha de entrega
	LateSeconds int64 // segundos de retraso
	TestsPassed int // casos que paso
	TestsTotal int // casos totales
	Grade *float64 // nota final
	ReturnedAt *time.Time // cuando se devolvio
	Origin string // si la retroalimentacion es de la IA, editada o del profesor
	AIGrade *float64 // nota que propuso la IA
	ReviewMs int64 // tiempo de revision del profesor
	Feedback string // retroalimentacion final
	AIModel string // modelo de IA usado si aplica
}

// arma la planilla de notas de una clase del profesor
func (s *Store) GradeSheet(teacherID, groupID string) (*GradeSheet, error) {
	g, err := s.ownedGroup(s.db, teacherID, groupID) // la clase debe ser del profesor
	if err != nil {
		return nil, err
	}
	if err := s.fillGroup(g); err != nil { // completa los estudiantes
		return nil, err
	}
	assignments, err := s.groupAssignments(groupID, false) // talleres de la clase
	if err != nil {
		return nil, err
	}
	sort.SliceStable(assignments, func(i, j int) bool { return assignments[i].CreatedAt.Before(assignments[j].CreatedAt) }) // del mas viejo al mas nuevo
	sheet := &GradeSheet{GroupName: g.Name, CourseName: g.CourseName, Assignments: assignments}
	index := map[string]int{} // fila de cada estudiante
	for _, st := range g.Students { // una fila por estudiante
		index[st.ID] = len(sheet.Rows)
		sheet.Rows = append(sheet.Rows, GradeRow{Name: st.Name, Email: st.Email, Grades: map[string]*float64{}})
	}
	// notas devueltas, si hay varias entregas queda la ultima
	rows, err := s.db.Query(`SELECT s.student_id, s.assignment_id, r.grade FROM submissions s
		JOIN reviews r ON r.submission_id = s.id AND r.status = 'returned'
		WHERE s.group_id = ? AND s.kind = 'official' AND s.assignment_id IS NOT NULL
		ORDER BY s.created_at`, groupID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var student, assignment string
		var grade sql.NullFloat64
		if err := rows.Scan(&student, &assignment, &grade); err != nil {
			return nil, err
		}
		if i, ok := index[student]; ok && grade.Valid { // estudiante de la clase con nota
			sheet.Rows[i].Grades[assignment] = floatPtr(grade)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range sheet.Rows { // calcula el promedio de cada fila
		if n := len(sheet.Rows[i].Grades); n > 0 { // solo si tiene notas
			sum := 0.0
			for _, g := range sheet.Rows[i].Grades {
				sum += *g
			}
			avg := math.Round(sum/float64(n)*100) / 100 // redondeo a dos decimales
			sheet.Rows[i].Average = &avg
		}
	}
	return sheet, nil
}

// lista las revisiones devueltas de una clase para el CSV
func (s *Store) ReviewsExport(teacherID, groupID string) ([]ReviewExport, error) {
	if _, err := s.ownedGroup(s.db, teacherID, groupID); err != nil { // la clase debe ser del profesor
		return nil, err
	}
	rows, err := s.db.Query(`SELECT `+metaCols+`, u.name, u.email, COALESCE(a.title, ''),
			r.grade, r.returned_at, r.feedback_origin, r.ai_grade, r.review_ms, r.feedback,
			CASE WHEN r.feedback_origin IN ('ia', 'ia_editada') THEN r.ai_model ELSE '' END
		FROM submissions s
		JOIN users u ON u.id = s.student_id
		JOIN reviews r ON r.submission_id = s.id AND r.status = 'returned'
		LEFT JOIN assignments a ON a.id = s.assignment_id
		WHERE s.group_id = ? AND s.kind = 'official'
		ORDER BY u.name, s.created_at`, groupID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ReviewExport{} // lista vacia en vez de nil
	for rows.Next() {
		var e ReviewExport
		var grade, aiGrade sql.NullFloat64 // notas que pueden ser NULL
		var returned sql.NullString // fecha de devolucion
		m, err := scanMeta(rows, &e.StudentName, &e.Email, &e.Assignment, &grade, &returned, &e.Origin, &aiGrade, &e.ReviewMs, &e.Feedback, &e.AIModel) // datos de la entrega y columnas extra
		if err != nil {
			return nil, err
		}
		e.SubmittedAt, e.LateSeconds, e.TestsPassed, e.TestsTotal = m.CreatedAt, m.LateSeconds, m.TestsPassed, m.TestsTotal // copia los datos de la entrega
		e.Grade, e.ReturnedAt, e.AIGrade = floatPtr(grade), timePtr(returned), floatPtr(aiGrade) // convierte los NULL
		out = append(out, e)
	}
	return out, rows.Err()
}
