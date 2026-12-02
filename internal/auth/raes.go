package auth

import (
	"database/sql"
	"errors"
	"math"
	"sort"
	"strings"
	"time"
)

// niveles de logro de un RAE
const (
	LevelLow = "bajo" // insatisfactorio o bajo el estandar
	LevelMid = "medio" // competente
	LevelHigh = "alto" // ejemplar
)

var levelScore = map[string]float64{LevelLow: 1, LevelMid: 2, LevelHigh: 3} // valor numerico de cada nivel

// vacio o uno de los tres niveles
func ValidLevel(level string) bool {
	return level == "" || levelScore[level] > 0
}

// resultado de aprendizaje esperado de una materia
type RAE struct {
	ID string `json:"id"` // identificador
	CourseID string `json:"course_id"` // materia
	Code string `json:"code"` // codigo, por ejemplo RAE 4
	Description string `json:"description"` // descripcion
}

// nivel de un RAE en la revision de una entrega
type ReviewRAE struct {
	RAEID string `json:"rae_id"` // RAE
	Code string `json:"code"` // codigo
	Description string `json:"description"` // descripcion
	Level string `json:"level,omitempty"` // nivel que puso el profesor
	AILevel string `json:"ai_level,omitempty"` // nivel que propuso la IA
}

// nivel de un RAE que ve el estudiante
type StudentRAE struct {
	Code string `json:"code"` // codigo
	Description string `json:"description"` // descripcion
	Level string `json:"level"` // nivel
}

// lee una lista de RAE
func scanRAEs(rows *sql.Rows) ([]RAE, error) {
	defer rows.Close()
	out := []RAE{} // lista vacia en vez de nil
	for rows.Next() {
		var r RAE
		if err := rows.Scan(&r.ID, &r.CourseID, &r.Code, &r.Description); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// revisa que el profesor sea dueño o coprofesor de la materia
func ownsCourse(q querier, teacherID, courseID string) error {
	var n int
	if err := q.QueryRow(`SELECT COUNT(*) FROM course_staff WHERE course_id = ? AND teacher_id = ?`, courseID, teacherID).Scan(&n); err != nil {
		return err
	}
	if n == 0 { // no tiene acceso
		return ErrNotFound
	}
	return nil
}

// RAE de una materia del profesor en su orden
func (s *Store) CourseRAEs(teacherID, courseID string) ([]RAE, error) {
	if err := ownsCourse(s.db, teacherID, courseID); err != nil { // la materia debe ser del profesor
		return nil, err
	}
	rows, err := s.db.Query(`SELECT id, course_id, code, description FROM course_raes
		WHERE course_id = ? ORDER BY position, created_at`, courseID)
	if err != nil {
		return nil, err
	}
	return scanRAEs(rows)
}

// RAE de todas las materias del profesor agrupados por materia
func (s *Store) teacherRAEs(teacherID string) (map[string][]RAE, error) {
	rows, err := s.db.Query(`SELECT r.id, r.course_id, r.code, r.description FROM course_raes r
		JOIN courses c ON c.id = r.course_id
		WHERE c.id IN (SELECT course_id FROM course_staff WHERE teacher_id = ?) ORDER BY r.position, r.created_at`, teacherID)
	if err != nil {
		return nil, err
	}
	list, err := scanRAEs(rows)
	if err != nil {
		return nil, err
	}
	out := map[string][]RAE{} // RAE por materia
	for _, r := range list {
		out[r.CourseID] = append(out[r.CourseID], r)
	}
	return out, nil
}

// agrega un RAE al final de la lista de la materia
func (s *Store) CreateRAE(teacherID, courseID, code, description string) (*RAE, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := ownsCourse(tx, teacherID, courseID); err != nil { // la materia debe ser del profesor
		return nil, err
	}
	id, err := randomHex(12) // id nuevo
	if err != nil {
		return nil, err
	}
	r := &RAE{ID: id, CourseID: courseID, Code: strings.TrimSpace(code), Description: strings.TrimSpace(description)} // RAE nuevo
	if _, err := tx.Exec(`INSERT INTO course_raes (id, course_id, code, description, position, created_at)
		VALUES (?, ?, ?, ?, (SELECT COALESCE(MAX(position), -1) + 1 FROM course_raes WHERE course_id = ?), ?)`,
		r.ID, r.CourseID, r.Code, r.Description, courseID, fmtTime(time.Now())); err != nil { // la posicion es la siguiente a la ultima
		return nil, err
	}
	return r, tx.Commit()
}

// edita un RAE de una materia del profesor
func (s *Store) UpdateRAE(teacherID, raeID, code, description string) error {
	return affected(s.db.Exec(`UPDATE course_raes SET code = ?, description = ?
		WHERE id = ? AND course_id IN (SELECT course_id FROM course_staff WHERE teacher_id = ?)`,
		strings.TrimSpace(code), strings.TrimSpace(description), raeID, teacherID))
}

// borra un RAE de una materia del profesor
func (s *Store) DeleteRAE(teacherID, raeID string) error {
	return affected(s.db.Exec(`DELETE FROM course_raes
		WHERE id = ? AND course_id IN (SELECT course_id FROM course_staff WHERE teacher_id = ?)`, raeID, teacherID))
}

// RAE de la materia de una entrega con los niveles que tiene
func reviewRAEs(q querier, submissionID string) ([]ReviewRAE, error) {
	rows, err := q.Query(`SELECT r.id, r.code, r.description, COALESCE(l.level, ''), COALESCE(l.ai_level, '')
		FROM submissions s
		JOIN class_groups g ON g.id = s.group_id
		JOIN course_raes r ON r.course_id = g.course_id
		LEFT JOIN review_raes l ON l.rae_id = r.id AND l.submission_id = s.id
		WHERE s.id = ? ORDER BY r.position, r.created_at`, submissionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ReviewRAE{} // lista vacia en vez de nil
	for rows.Next() {
		var r ReviewRAE
		if err := rows.Scan(&r.RAEID, &r.Code, &r.Description, &r.Level, &r.AILevel); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// fila para review_raes solo si el RAE es de la materia de la entrega, %s son los valores
const raeOfSubmission = `SELECT ?, r.id, %s FROM course_raes r
	JOIN class_groups g ON g.course_id = r.course_id
	JOIN submissions s ON s.group_id = g.id
	WHERE s.id = ? AND r.id = ?`

// guarda los niveles que puso el profesor
func saveTeacherLevels(q querier, submissionID string, levels map[string]string) error {
	for raeID, level := range levels {
		if !ValidLevel(level) { // nivel desconocido
			return errors.New("nivel de RAE inválido")
		}
		if _, err := q.Exec(`INSERT INTO review_raes (submission_id, rae_id, level)
			`+strings.Replace(raeOfSubmission, "%s", "?", 1)+`
			ON CONFLICT(submission_id, rae_id) DO UPDATE SET level = excluded.level`,
			submissionID, level, submissionID, raeID); err != nil { // inserta o actualiza el nivel
			return err
		}
	}
	return nil
}

// guarda los niveles que propuso la IA, prefill tambien llena el nivel del profesor si estaba vacio
func saveAILevels(q querier, submissionID string, levels map[string]string, prefill bool) error {
	for raeID, level := range levels {
		if !ValidLevel(level) { // nivel desconocido
			return errors.New("nivel de RAE inválido")
		}
		initial := "" // nivel del profesor inicial
		if prefill { // la IA precarga el nivel
			initial = level
		}
		if _, err := q.Exec(`INSERT INTO review_raes (submission_id, rae_id, level, ai_level)
			`+strings.Replace(raeOfSubmission, "%s", "?, ?", 1)+`
			ON CONFLICT(submission_id, rae_id) DO UPDATE SET ai_level = excluded.ai_level,
				level = CASE WHEN review_raes.level = '' THEN excluded.level ELSE review_raes.level END`,
			submissionID, initial, level, submissionID, raeID); err != nil { // no pisa un nivel que el profesor ya puso
			return err
		}
	}
	return nil
}

// niveles por RAE de revisiones ya devueltas, que es lo que puede ver el estudiante
func (s *Store) returnedRAELevels(submissionIDs []string) (map[string][]StudentRAE, error) {
	out := map[string][]StudentRAE{} // niveles por entrega
	if len(submissionIDs) == 0 { // nada que consultar
		return out, nil
	}
	args, ph := inArgs(submissionIDs) // argumentos del IN
	rows, err := s.db.Query(`SELECT l.submission_id, r.code, r.description, l.level
		FROM review_raes l
		JOIN course_raes r ON r.id = l.rae_id
		JOIN reviews v ON v.submission_id = l.submission_id AND v.status = 'returned'
		WHERE l.level != '' AND l.submission_id IN (`+ph+`)
		ORDER BY r.position, r.created_at`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var r StudentRAE
		if err := rows.Scan(&id, &r.Code, &r.Description, &r.Level); err != nil {
			return nil, err
		}
		out[id] = append(out[id], r) // agrega a su entrega
	}
	return out, rows.Err()
}

// ultimo nivel y nota de un estudiante en un RAE
type RAEStanding struct {
	Level string `json:"level"` // nivel
	Grade float64 `json:"grade"` // nota de esa entrega
}

// estudiante en la matriz de RAE
type StudentPoint struct {
	ID string `json:"id"` // id
	Name string `json:"name"` // nombre
	AverageGrade *float64 `json:"average_grade,omitempty"` // promedio de notas devueltas
	Graded int `json:"graded"` // entregas con nota
	Standings map[string]RAEStanding `json:"standings"` // nivel por RAE
}

// matriz de rendimiento por RAE de una clase
type RAEMatrix struct {
	RAEs []RAE `json:"raes"` // columnas
	Students []StudentPoint `json:"students"` // filas
}

// arma la matriz con el promedio y el ultimo nivel por RAE de cada estudiante
func (s *Store) GroupRAEMatrix(teacherID, groupID string) (*RAEMatrix, error) {
	g, err := s.ownedGroup(s.db, teacherID, groupID) // la clase debe ser del profesor
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(`SELECT id, course_id, code, description FROM course_raes
		WHERE course_id = ? ORDER BY position, created_at`, g.CourseID)
	if err != nil {
		return nil, err
	}
	m := &RAEMatrix{Students: []StudentPoint{}} // lista vacia en vez de nil
	if m.RAEs, err = scanRAEs(rows); err != nil { // RAE de la materia
		return nil, err
	}

	// promedio de notas devueltas de cada estudiante
	rows, err = s.db.Query(`SELECT u.id, u.name, AVG(v.grade), COUNT(v.grade)
		FROM group_students gs
		JOIN users u ON u.id = gs.student_id
		LEFT JOIN submissions s ON s.group_id = gs.group_id AND s.student_id = gs.student_id AND s.kind = 'official'
		LEFT JOIN reviews v ON v.submission_id = s.id AND v.status = 'returned'
		WHERE gs.group_id = ?
		GROUP BY u.id`, groupID)
	if err != nil {
		return nil, err
	}
	index := map[string]int{} // posicion de cada estudiante
	for rows.Next() {
		var p StudentPoint
		var avg sql.NullFloat64
		if err := rows.Scan(&p.ID, &p.Name, &avg, &p.Graded); err != nil {
			rows.Close()
			return nil, err
		}
		if avg.Valid { // tiene notas
			v := math.Round(avg.Float64*100) / 100 // dos decimales
			p.AverageGrade = &v
		}
		p.Standings = map[string]RAEStanding{} // sin niveles aun
		index[p.ID] = len(m.Students)
		m.Students = append(m.Students, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// niveles devueltos en orden, el ultimo de cada RAE queda
	rows, err = s.db.Query(`SELECT s.student_id, l.rae_id, l.level, v.grade
		FROM review_raes l
		JOIN submissions s ON s.id = l.submission_id
		JOIN reviews v ON v.submission_id = s.id AND v.status = 'returned'
		WHERE s.group_id = ? AND s.kind = 'official' AND l.level != '' AND v.grade IS NOT NULL
		ORDER BY s.created_at, s.id`, groupID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var studentID, raeID string
		var standing RAEStanding
		if err := rows.Scan(&studentID, &raeID, &standing.Level, &standing.Grade); err != nil {
			return nil, err
		}
		if i, ok := index[studentID]; ok { // estudiante inscrito
			m.Students[i].Standings[raeID] = standing // queda el mas reciente
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(m.Students, func(i, j int) bool {
		return strings.ToLower(m.Students[i].Name) < strings.ToLower(m.Students[j].Name) // orden alfabetico sin importar mayusculas
	})
	return m, nil
}
