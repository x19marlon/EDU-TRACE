package auth

import (
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// umbrales de las alertas tempranas
const (
	alertInactiveDays = 14 // dias sin actividad para alertar
	alertFailStreak = 8 // compilaciones seguidas con error
	alertLowRAEs = 2 // RAE en nivel bajo para alertar
	alertLowAverage = 3.0 // promedio bajo
	alertMinGrades = 2 // notas minimas para calcular el promedio
)

// estudiante con alertas y sus motivos
type StudentAlert struct {
	StudentID string `json:"student_id"` // id del estudiante
	Name string `json:"name"` // nombre
	Reasons []string `json:"reasons"` // motivos de la alerta
}

// ultima nota devuelta de un taller
type latestGrade struct {
	assignmentID string // taller
	grade *float64 // nota
	returnedAt time.Time // cuando se devolvio
}

// datos de un estudiante en la clase para calcular alertas
type studentFacts struct {
	joined time.Time // cuando se inscribio
	lastSubmission time.Time // ultima entrega o intento
	streak int // compilaciones fallidas seguidas recientes
	streakOpen bool // la racha sigue abierta
	submitted map[string]bool // talleres entregados
	grades map[string]latestGrade // ultima nota por taller
	raeLevels map[string]string // ultimo nivel por RAE
}

// escoge singular o plural
func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// reune los datos de todos los estudiantes de una clase, since limita la racha de errores a lo reciente
func (s *Store) groupFacts(groupID string, since time.Time) (map[string]*studentFacts, map[string]string, error) {
	facts := map[string]*studentFacts{} // datos por estudiante
	names := map[string]string{} // nombre por estudiante
	// estudiantes inscritos
	rows, err := s.db.Query(`SELECT u.id, u.name, gs.joined_at FROM group_students gs JOIN users u ON u.id = gs.student_id
		WHERE gs.group_id = ? ORDER BY u.name`, groupID)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var id, name, joined string
		if err := rows.Scan(&id, &name, &joined); err != nil {
			rows.Close()
			return nil, nil, err
		}
		names[id] = name // guarda el nombre
		facts[id] = &studentFacts{joined: parseTime(joined), streakOpen: true, submitted: map[string]bool{}, grades: map[string]latestGrade{}, raeLevels: map[string]string{}} // datos vacios
	}
	rows.Close()

	// entregas e intentos de la mas nueva a la mas vieja
	rows, err = s.db.Query(`SELECT student_id, kind, COALESCE(assignment_id, ''), success, created_at FROM submissions
		WHERE group_id = ? ORDER BY created_at DESC`, groupID)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var student, kind, assignment, created string
		var success bool
		if err := rows.Scan(&student, &kind, &assignment, &success, &created); err != nil {
			rows.Close()
			return nil, nil, err
		}
		f := facts[student] // datos del estudiante
		if f == nil { // ya no esta inscrito
			continue
		}
		at := parseTime(created) // fecha
		if at.After(f.lastSubmission) { // ultima actividad
			f.lastSubmission = at
		}
		if kind == KindOfficial && assignment != "" { // entrega oficial de un taller
			f.submitted[assignment] = true
		}
		if f.streakOpen && at.After(since) { // cuenta la racha desde lo mas reciente
			if success { // una compilacion buena corta la racha
				f.streakOpen = false
			} else { // otra con error
				f.streak++
			}
		}
	}
	rows.Close()

	// notas devueltas en orden, la ultima de cada taller queda
	rows, err = s.db.Query(`SELECT s.student_id, COALESCE(s.assignment_id, s.id), r.grade, r.returned_at FROM reviews r
		JOIN submissions s ON s.id = r.submission_id
		WHERE s.group_id = ? AND r.status = 'returned' ORDER BY r.returned_at`, groupID)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var student, assignment string
		var grade sql.NullFloat64
		var returned sql.NullString
		if err := rows.Scan(&student, &assignment, &grade, &returned); err != nil {
			rows.Close()
			return nil, nil, err
		}
		if f := facts[student]; f != nil { // estudiante inscrito
			f.grades[assignment] = latestGrade{assignmentID: assignment, grade: floatPtr(grade), returnedAt: parseTime(returned.String)}
		}
	}
	rows.Close()

	// niveles por RAE en orden, el ultimo de cada RAE queda
	rows, err = s.db.Query(`SELECT s.student_id, ra.code, rr.level FROM review_raes rr
		JOIN reviews r ON r.submission_id = rr.submission_id AND r.status = 'returned'
		JOIN submissions s ON s.id = rr.submission_id
		JOIN course_raes ra ON ra.id = rr.rae_id
		WHERE s.group_id = ? AND rr.level != '' ORDER BY r.returned_at`, groupID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var student, code, level string
		if err := rows.Scan(&student, &code, &level); err != nil {
			return nil, nil, err
		}
		if f := facts[student]; f != nil {
			f.raeLevels[code] = level // ultimo nivel
		}
	}
	return facts, names, rows.Err()
}

// promedio de las notas y cuantas hay
func average(grades map[string]latestGrade) (float64, int) {
	var sum float64
	n := 0
	for _, g := range grades {
		if g.grade != nil { // solo talleres con nota
			sum += *g.grade
			n++
		}
	}
	if n == 0 { // sin notas
		return 0, 0
	}
	return sum / float64(n), n
}

// lista los motivos de alerta de un estudiante
func (f *studentFacts) reasons(now time.Time, due []string) []string {
	var out []string
	missing := 0 // talleres vencidos sin entregar
	for _, id := range due {
		if !f.submitted[id] { // no entrego
			missing++
		}
	}
	if missing > 0 {
		out = append(out, fmt.Sprintf("No entregó %d %s con la fecha límite vencida", missing, plural(missing, "taller", "talleres")))
	}
	inactive := alertInactiveDays * 24 * time.Hour // plazo de inactividad
	if now.Sub(f.joined) > inactive { // solo si lleva suficiente tiempo inscrito
		if f.lastSubmission.IsZero() { // nunca hizo nada
			out = append(out, "No ha compilado ni enviado nada en esta clase")
		} else if now.Sub(f.lastSubmission) > inactive { // lleva mucho sin actividad
			out = append(out, fmt.Sprintf("Sin actividad en la clase desde hace %d días", int(now.Sub(f.lastSubmission).Hours()/24)))
		}
	}
	if f.streak >= alertFailStreak { // racha larga de errores
		out = append(out, fmt.Sprintf("Sus últimas %d compilaciones tienen errores", f.streak))
	}
	var low []string // RAE en nivel bajo
	for code, level := range f.raeLevels {
		if level == "bajo" {
			low = append(low, code)
		}
	}
	if len(low) >= alertLowRAEs { // varios RAE bajos
		sort.Strings(low) // orden fijo
		out = append(out, "Nivel bajo en "+strings.Join(low, ", "))
	}
	if avg, n := average(f.grades); n >= alertMinGrades && avg < alertLowAverage { // promedio bajo con suficientes notas
		out = append(out, fmt.Sprintf("Promedio de %.1f en %d talleres revisados", round1(avg), n))
	}
	return out
}

// talleres de la clase con la fecha limite vencida
func (s *Store) dueAssignments(groupID string, now time.Time) ([]string, error) {
	return queryIDs(s.db, `SELECT id FROM assignments WHERE group_id = ? AND due_at IS NOT NULL AND due_at < ?`, groupID, fmtTime(now))
}

// alertas tempranas de todos los estudiantes de una clase del profesor
func (s *Store) StudentAlerts(teacherID, groupID string, now time.Time) ([]StudentAlert, error) {
	if _, err := s.ownedGroup(s.db, teacherID, groupID); err != nil { // la clase debe ser del profesor
		return nil, err
	}
	due, err := s.dueAssignments(groupID, now) // talleres vencidos
	if err != nil {
		return nil, err
	}
	facts, names, err := s.groupFacts(groupID, now.Add(-7*24*time.Hour)) // racha de errores de la ultima semana
	if err != nil {
		return nil, err
	}
	out := []StudentAlert{} // solo estudiantes con algun motivo
	for id, f := range facts {
		if r := f.reasons(now, due); len(r) > 0 {
			out = append(out, StudentAlert{StudentID: id, Name: names[id], Reasons: r})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i].Reasons) != len(out[j].Reasons) { // primero los que tienen mas motivos
			return len(out[i].Reasons) > len(out[j].Reasons)
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// un taller en el reporte del estudiante
type ReportAssignment struct {
	Title string `json:"title"` // taller
	DueAt *time.Time `json:"due_at,omitempty"` // fecha limite
	SubmittedAt *time.Time `json:"submitted_at,omitempty"` // ultima entrega
	LateSeconds int64 `json:"late_seconds,omitempty"` // retraso
	Submissions int `json:"submissions"` // entregas oficiales
	TestsPassed int `json:"tests_passed"` // casos que paso
	TestsTotal int `json:"tests_total"` // casos totales
	Grade *float64 `json:"grade,omitempty"` // nota
	ReturnedAt *time.Time `json:"returned_at,omitempty"` // cuando se devolvio
	Origin string `json:"origin,omitempty"` // origen de la retroalimentacion
	Criteria []ReviewCriterion `json:"criteria,omitempty"` // puntajes por criterio
}

// nivel del estudiante en un RAE
type ReportRAE struct {
	Code string `json:"code"` // codigo del RAE
	Description string `json:"description"` // descripcion
	Level string `json:"level,omitempty"` // ultimo nivel
}

// reporte imprimible de un estudiante
type StudentReport struct {
	Name string `json:"name"` // nombre
	Email string `json:"email"` // email
	CourseName string `json:"course_name"` // materia
	GroupName string `json:"group_name"` // clase
	GeneratedAt time.Time `json:"generated_at"` // fecha del reporte
	Assignments []ReportAssignment `json:"assignments"` // talleres
	RAEs []ReportRAE `json:"raes"` // niveles por RAE
	Average *float64 `json:"average,omitempty"` // promedio
	Attempts int `json:"attempts"` // intentos
	Officials int `json:"officials"` // entregas oficiales
	LastActivity *time.Time `json:"last_activity,omitempty"` // ultima actividad
	Questions int `json:"questions"` // preguntas hechas
	Alerts []string `json:"alerts"` // alertas actuales
}

// arma el reporte de un estudiante de una clase del profesor
func (s *Store) StudentReport(teacherID, groupID, studentID string, now time.Time) (*StudentReport, error) {
	g, err := s.ownedGroup(s.db, teacherID, groupID) // la clase debe ser del profesor
	if err != nil {
		return nil, err
	}
	rep := &StudentReport{CourseName: g.CourseName, GroupName: g.Name, GeneratedAt: now.UTC(), Assignments: []ReportAssignment{}, RAEs: []ReportRAE{}, Alerts: []string{}} // reporte vacio
	err = s.db.QueryRow(`SELECT u.name, u.email FROM group_students gs JOIN users u ON u.id = gs.student_id
		WHERE gs.group_id = ? AND gs.student_id = ?`, groupID, studentID).Scan(&rep.Name, &rep.Email) // el estudiante debe estar inscrito
	if errors.Is(err, sql.ErrNoRows) { // no esta en la clase
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var last sql.NullString // ultima actividad
	if err := s.db.QueryRow(`SELECT COUNT(*) FILTER (WHERE kind = 'attempt'), COUNT(*) FILTER (WHERE kind = 'official'), MAX(created_at),
			(SELECT COUNT(*) FROM review_questions q JOIN submissions qs ON qs.id = q.submission_id WHERE qs.group_id = ? AND qs.student_id = ?)
		FROM submissions WHERE group_id = ? AND student_id = ?`, groupID, studentID, groupID, studentID).
		Scan(&rep.Attempts, &rep.Officials, &last, &rep.Questions); err != nil { // intentos, entregas, ultima actividad y preguntas
		return nil, err
	}
	rep.LastActivity = timePtr(last) // puede no tener actividad

	assignments, err := s.groupAssignments(groupID, false) // talleres de la clase
	if err != nil {
		return nil, err
	}
	byID := map[string]int{} // posicion de cada taller en el reporte
	for i, a := range assignments {
		byID[a.ID] = i
		rep.Assignments = append(rep.Assignments, ReportAssignment{Title: a.Title, DueAt: a.DueAt})
	}
	// entregas oficiales del estudiante con su revision devuelta
	rows, err := s.db.Query(`SELECT `+metaCols+`, r.grade, r.returned_at, COALESCE(r.feedback_origin, '')
		FROM submissions s LEFT JOIN reviews r ON r.submission_id = s.id AND r.status = 'returned'
		WHERE s.group_id = ? AND s.student_id = ? AND s.kind = 'official' AND s.assignment_id IS NOT NULL
		ORDER BY s.created_at`, groupID, studentID)
	if err != nil {
		return nil, err
	}
	latest := map[int]string{} // ultima entrega devuelta por taller
	for rows.Next() {
		var grade sql.NullFloat64
		var returned sql.NullString
		var origin string
		m, err := scanMeta(rows, &grade, &returned, &origin) // datos de la entrega
		if err != nil {
			rows.Close()
			return nil, err
		}
		i, ok := byID[m.AssignmentID] // taller de la entrega
		if !ok { // taller borrado
			continue
		}
		a := &rep.Assignments[i] // fila del taller
		at := m.CreatedAt // fecha de entrega
		a.Submissions++ // una entrega mas
		a.SubmittedAt, a.LateSeconds, a.TestsPassed, a.TestsTotal = &at, m.LateSeconds, m.TestsPassed, m.TestsTotal // queda la ultima por el orden
		if returned.Valid { // tiene revision devuelta
			a.Grade, a.ReturnedAt, a.Origin = floatPtr(grade), timePtr(returned), origin
			latest[i] = m.ID // entrega para buscar sus criterios
		}
	}
	rows.Close()
	var sum float64 // suma de notas
	graded := 0 // talleres con nota
	for i, id := range latest { // criterios y promedio
		if rep.Assignments[i].ReturnedAt == nil { // la ultima entrega aun no esta devuelta
			continue
		}
		if rep.Assignments[i].Criteria, err = reviewCriteria(s.db, id); err != nil { // puntajes por criterio
			return nil, err
		}
		if g := rep.Assignments[i].Grade; g != nil { // suma la nota
			sum += *g
			graded++
		}
	}
	if graded > 0 { // promedio si hay notas
		avg := round1(sum / float64(graded))
		rep.Average = &avg
	}

	due, err := s.dueAssignments(groupID, now) // talleres vencidos para las alertas
	if err != nil {
		return nil, err
	}
	facts, _, err := s.groupFacts(groupID, now.Add(-7*24*time.Hour)) // datos de la clase
	if err != nil {
		return nil, err
	}
	f := facts[studentID] // datos del estudiante
	raes, err := s.db.Query(`SELECT code, description FROM course_raes WHERE course_id = ? ORDER BY position, created_at`, g.CourseID) // RAE de la materia
	if err != nil {
		return nil, err
	}
	defer raes.Close()
	for raes.Next() {
		var r ReportRAE
		if err := raes.Scan(&r.Code, &r.Description); err != nil {
			return nil, err
		}
		if f != nil { // nivel del estudiante en el RAE
			r.Level = f.raeLevels[r.Code]
		}
		rep.RAEs = append(rep.RAEs, r)
	}
	if f != nil { // alertas del estudiante
		rep.Alerts = append(rep.Alerts, f.reasons(now, due)...)
	}
	return rep, raes.Err()
}

// una revision devuelta en la grafica de progreso del estudiante
type ProgressPoint struct {
	Title string `json:"title"` // taller
	ReturnedAt time.Time `json:"returned_at"` // fecha de devolucion
	Grade *float64 `json:"grade,omitempty"` // nota
	TestsPassed int `json:"tests_passed"` // casos que paso
	TestsTotal int `json:"tests_total"` // casos totales
	Levels map[string]string `json:"levels"` // nivel por RAE
}

// RAE con el ultimo nivel del estudiante
type ProgressRAE struct {
	Code string `json:"code"` // codigo
	Description string `json:"description"` // descripcion
	Latest string `json:"latest,omitempty"` // ultimo nivel
}

// progreso del estudiante en una clase
type ProgressGroup struct {
	GroupID string `json:"group_id"` // clase
	GroupName string `json:"group_name"` // nombre de la clase
	CourseName string `json:"course_name"` // materia
	Points []ProgressPoint `json:"points"` // revisiones devueltas en orden
	RAEs []ProgressRAE `json:"raes"` // RAE de la materia
	Average *float64 `json:"average,omitempty"` // promedio
}

// progreso del estudiante en cada una de sus clases
func (s *Store) StudentProgress(studentID string) ([]ProgressGroup, error) {
	groups, err := s.studentGroups(studentID) // clases del estudiante
	if err != nil {
		return nil, err
	}
	out := []ProgressGroup{}
	for _, g := range groups { // una por una
		pg := ProgressGroup{GroupID: g.ID, GroupName: g.Name, CourseName: g.CourseName, Points: []ProgressPoint{}, RAEs: []ProgressRAE{}} // progreso vacio
		// revisiones devueltas de la clase en orden
		rows, err := s.db.Query(`SELECT `+metaCols+`, COALESCE(a.title, 'Práctica libre'), r.grade, r.returned_at
			FROM submissions s JOIN reviews r ON r.submission_id = s.id AND r.status = 'returned'
			LEFT JOIN assignments a ON a.id = s.assignment_id
			WHERE s.group_id = ? AND s.student_id = ? ORDER BY r.returned_at`, g.ID, studentID)
		if err != nil {
			return nil, err
		}
		var ids []string // entregas de cada punto
		for rows.Next() {
			var p ProgressPoint
			var grade sql.NullFloat64
			var returned string
			m, err := scanMeta(rows, &p.Title, &grade, &returned) // datos de la entrega y de la revision
			if err != nil {
				rows.Close()
				return nil, err
			}
			p.Grade, p.ReturnedAt, p.TestsPassed, p.TestsTotal, p.Levels = floatPtr(grade), parseTime(returned), m.TestsPassed, m.TestsTotal, map[string]string{} // arma el punto
			pg.Points = append(pg.Points, p)
			ids = append(ids, m.ID)
		}
		rows.Close()
		var sum float64
		n := 0
		for i, id := range ids { // niveles por RAE de cada punto
			lrows, err := s.db.Query(`SELECT ra.code, rr.level FROM review_raes rr JOIN course_raes ra ON ra.id = rr.rae_id
				WHERE rr.submission_id = ? AND rr.level != ''`, id)
			if err != nil {
				return nil, err
			}
			for lrows.Next() {
				var code, level string
				if err := lrows.Scan(&code, &level); err != nil {
					lrows.Close()
					return nil, err
				}
				pg.Points[i].Levels[code] = level // nivel en ese RAE
			}
			lrows.Close()
			if g := pg.Points[i].Grade; g != nil { // suma la nota
				sum += *g
				n++
			}
		}
		if n > 0 { // promedio
			avg := round1(sum / float64(n))
			pg.Average = &avg
		}
		// RAE de la materia de la clase
		rrows, err := s.db.Query(`SELECT ra.code, ra.description FROM course_raes ra JOIN class_groups cg ON cg.course_id = ra.course_id
			WHERE cg.id = ? ORDER BY ra.position, ra.created_at`, g.ID)
		if err != nil {
			return nil, err
		}
		for rrows.Next() {
			var r ProgressRAE
			if err := rrows.Scan(&r.Code, &r.Description); err != nil {
				rrows.Close()
				return nil, err
			}
			for _, p := range pg.Points { // busca el ultimo nivel de este RAE
				if l := p.Levels[r.Code]; l != "" { // queda el mas reciente
					r.Latest = l
				}
			}
			pg.RAEs = append(pg.RAEs, r)
		}
		rrows.Close()
		out = append(out, pg)
	}
	return out, nil
}

// resultado del estudiante en un ejercicio de practica
type PracticeResult struct {
	ExerciseID string `json:"exercise_id"` // ejercicio
	Attempts int `json:"attempts"` // intentos
	BestPassed int `json:"best_passed"` // mejor numero de casos pasados
	Total int `json:"total"` // casos del ejercicio
	SolvedAt *time.Time `json:"solved_at,omitempty"` // primera vez que lo resolvio
	LastAt time.Time `json:"last_at"` // ultimo intento
}

// guarda un intento de practica conservando el mejor resultado
func (s *Store) RecordPractice(studentID, exerciseID string, passed, total int) error {
	now := fmtTime(time.Now())
	var solved any // NULL si no lo resolvio
	if total > 0 && passed == total { // paso todos los casos
		solved = now
	}
	_, err := s.db.Exec(`INSERT INTO practice_results (student_id, exercise_id, attempts, best_passed, total, solved_at, last_at)
		VALUES (?, ?, 1, ?, ?, ?, ?)
		ON CONFLICT(student_id, exercise_id) DO UPDATE SET attempts = practice_results.attempts + 1, best_passed = GREATEST(practice_results.best_passed, excluded.best_passed),
			total = excluded.total, solved_at = COALESCE(practice_results.solved_at, excluded.solved_at), last_at = excluded.last_at`,
		studentID, exerciseID, passed, total, solved, now) // crea la fila o actualiza la existente
	return err
}

// resultados de practica del estudiante por ejercicio
func (s *Store) PracticeResults(studentID string) (map[string]PracticeResult, error) {
	rows, err := s.db.Query(`SELECT exercise_id, attempts, best_passed, total, solved_at, last_at FROM practice_results WHERE student_id = ?`, studentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]PracticeResult{} // resultado por ejercicio
	for rows.Next() {
		var r PracticeResult
		var solved sql.NullString
		var last string
		if err := rows.Scan(&r.ExerciseID, &r.Attempts, &r.BestPassed, &r.Total, &solved, &last); err != nil {
			return nil, err
		}
		r.SolvedAt, r.LastAt = timePtr(solved), parseTime(last) // fechas
		out[r.ExerciseID] = r
	}
	return out, rows.Err()
}

// ultima entrega de un estudiante para comparar similitud
type SimilarityDoc struct {
	SubmissionID string // entrega
	StudentID string // estudiante
	StudentName string // nombre
	Code string // codigo
}

// ultima entrega oficial de cada estudiante en un taller, para detectar codigo similar
func (s *Store) SimilarityInput(teacherID, groupID, assignmentID string) ([]SimilarityDoc, error) {
	if _, err := s.ownedGroup(s.db, teacherID, groupID); err != nil { // la clase debe ser del profesor
		return nil, err
	}
	rows, err := s.db.Query(`SELECT s.id, s.student_id, u.name, s.code FROM submissions s
		JOIN users u ON u.id = s.student_id
		WHERE s.group_id = ? AND s.assignment_id = ? AND s.kind = 'official'
			AND s.created_at = (SELECT MAX(s2.created_at) FROM submissions s2
				WHERE s2.group_id = s.group_id AND s2.assignment_id = s.assignment_id AND s2.student_id = s.student_id AND s2.kind = 'official')`,
		groupID, assignmentID) // solo la mas reciente de cada estudiante
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SimilarityDoc
	for rows.Next() {
		var d SimilarityDoc
		if err := rows.Scan(&d.SubmissionID, &d.StudentID, &d.StudentName, &d.Code); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
