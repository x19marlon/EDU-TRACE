package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"log/slog"
	"math/big"
	"sort"
	"strings"
	"time"

	"github.com/marlon/edu-trace/internal/model"
)

// errores generales de clases e inscripcion
var (
	ErrNotFound = errors.New("no encontrado") // no existe o el usuario no tiene acceso, no se distingue para no revelar nada
	ErrInvalidCode = errors.New("el código de clase no existe") // codigo de ingreso incorrecto
	ErrNotEnrolled = errors.New("no estás inscrito en esa clase") // no pertenece a la clase
	ErrMonitorOfCourse = errors.New("ya eres monitor de esta materia, así que no puedes inscribirte en ella como estudiante") // monitor de la misma materia
)

// materia de un profesor
type Course struct {
	ID string `json:"id"` // identificador
	TeacherID string `json:"teacher_id"` // dueño
	Name string `json:"name"` // nombre
	CreatedAt time.Time `json:"created_at"` // fecha de creacion
}

// clase dentro de una materia
type Group struct {
	ID string `json:"id"` // identificador
	CourseID string `json:"course_id"` // materia
	Name string `json:"name"` // nombre
	JoinCode string `json:"join_code"` // codigo de ingreso
	StudentIDs []string `json:"student_ids"` // estudiantes, solo en el formato json viejo
	CreatedAt time.Time `json:"created_at"` // fecha de creacion
	AIMode string `json:"ai_mode"` // modo de IA
}

// tipos de envio
const (
	KindOfficial = "official" // entrega oficial que revisa el profesor
	KindAttempt = "attempt" // intento de compilacion
)

// datos de una entrega sin el codigo ni las salidas
type SubmissionMeta struct {
	ID string `json:"id"` // identificador
	Kind string `json:"kind"` // oficial o intento
	GroupID string `json:"group_id"` // clase
	AssignmentID string `json:"assignment_id,omitempty"` // taller al que responde
	StudentID string `json:"student_id"` // estudiante
	CreatedAt time.Time `json:"created_at"` // fecha
	Success bool `json:"success"` // compilo
	RunError string `json:"run_error,omitempty"` // error al ejecutar
	ExitCode int `json:"exit_code"` // codigo de salida
	Lines int `json:"lines"` // lineas de codigo
	HasAIFeedback bool `json:"has_ai_feedback"` // vio retroalimentacion de la IA antes de entregar
	ErrorSummary string `json:"error_summary,omitempty"` // primer error de g++
	CodeHash string `json:"code_hash,omitempty"` // hash de codigo y entrada para detectar intentos repetidos
	DueAt *time.Time `json:"due_at,omitempty"` // fecha limite del taller
	LateSeconds int64 `json:"late_seconds,omitempty"` // segundos de retraso
	LatePenalty *float64 `json:"late_penalty,omitempty"` // descuento por tardia
	TestsTotal int `json:"tests_total,omitempty"` // casos totales
	TestsPassed int `json:"tests_passed,omitempty"` // casos que paso
}

// indica si es un intento
func (m *SubmissionMeta) IsAttempt() bool { return m.Kind == KindAttempt }

// entrega completa con codigo y salidas
type Submission struct {
	SubmissionMeta // datos de la entrega
	Code string `json:"code"` // codigo fuente
	Stdin string `json:"stdin"` // entrada
	CompilerOutput string `json:"compiler_output"` // mensajes de g++
	ProgramOutput string `json:"program_output"` // salida del programa
	AIFeedback string `json:"ai_feedback"` // retroalimentación formal que vio el estudiante
	AIFeedbackInf string `json:"ai_feedback_informal"` // retroalimentación informal que vio el estudiante
	Tests []model.TestResult `json:"tests,omitempty"` // resultados de los casos
}

// columnas de submissions en el orden que leen scanMeta y scanSubmission
const (
	metaCols = `s.id, s.kind, s.group_id, COALESCE(s.assignment_id, ''), s.student_id, s.created_at,
		s.success, s.run_error, s.exit_code, s.lines, s.has_ai_feedback, s.error_summary, s.code_hash,
		(SELECT da.due_at FROM assignments da WHERE da.id = s.assignment_id),
		(SELECT da.late_penalty FROM assignments da WHERE da.id = s.assignment_id),
		(SELECT COUNT(*) FROM submission_tests st WHERE st.submission_id = s.id),
		(SELECT COUNT(*) FILTER (WHERE st.passed) FROM submission_tests st WHERE st.submission_id = s.id)`
	contentCols = `s.code, s.stdin, s.compiler_output, s.program_output, s.ai_feedback, s.ai_feedback_informal` // columnas pesadas que solo se leen cuando hacen falta
)

// lee los datos de una entrega y calcula el retraso, extra permite leer columnas adicionales
func scanMeta(sc scanner, extra ...any) (SubmissionMeta, error) {
	var m SubmissionMeta
	var created string
	var due sql.NullString // fecha limite que puede ser NULL
	var penalty sql.NullFloat64 // descuento que puede ser NULL
	dest := append([]any{&m.ID, &m.Kind, &m.GroupID, &m.AssignmentID, &m.StudentID, &created,
		&m.Success, &m.RunError, &m.ExitCode, &m.Lines, &m.HasAIFeedback, &m.ErrorSummary, &m.CodeHash, &due, &penalty, &m.TestsTotal, &m.TestsPassed}, extra...)
	if err := sc.Scan(dest...); err != nil {
		return m, err
	}
	m.CreatedAt = parseTime(created) // fecha de la entrega
	if m.DueAt = timePtr(due); m.DueAt != nil && m.CreatedAt.After(*m.DueAt) { // entrego despues de la fecha limite
		m.LateSeconds = int64(m.CreatedAt.Sub(*m.DueAt) / time.Second) // segundos de retraso
		m.LatePenalty = floatPtr(penalty) // descuento que aplica
	}
	return m, nil
}

// lee una entrega completa
func scanSubmission(sc scanner) (*Submission, error) {
	var sub Submission
	m, err := scanMeta(sc, &sub.Code, &sub.Stdin, &sub.CompilerOutput, &sub.ProgramOutput, &sub.AIFeedback, &sub.AIFeedbackInf) // datos mas contenido
	if err != nil {
		return nil, err
	}
	sub.SubmissionMeta = m
	return &sub, nil
}

const joinAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789" // letras y numeros sin los que se confunden como I, L, O, 0 y 1

// genera un codigo de ingreso aleatorio de 6 caracteres
func newJoinCode() (string, error) {
	b := make([]byte, 6)
	for i := range b {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(joinAlphabet)))) // posicion aleatoria segura
		if err != nil {
			return "", err
		}
		b[i] = joinAlphabet[n.Int64()]
	}
	return string(b), nil
}

// codigo en mayusculas sin espacios ni guiones
func NormalizeJoinCode(code string) string {
	code = strings.ToUpper(code)
	return strings.NewReplacer(" ", "", "-", "").Replace(code)
}

// crea una materia para el profesor
func (s *Store) CreateCourse(teacherID, name string) (*Course, error) {
	id, err := randomHex(12) // id nuevo
	if err != nil {
		return nil, err
	}
	c := &Course{ID: id, TeacherID: teacherID, Name: strings.TrimSpace(name), CreatedAt: time.Now().UTC()} // materia nueva
	if _, err := s.db.Exec(`INSERT INTO courses (id, teacher_id, name, created_at) VALUES (?, ?, ?, ?)`,
		c.ID, c.TeacherID, c.Name, fmtTime(c.CreatedAt)); err != nil {
		return nil, err
	}
	return c, nil
}

// CreateGroup crea una clase dentro de una materia del docente.
func (s *Store) CreateGroup(teacherID, courseID, name string) (*Group, error) {
	var owned int // si el profesor tiene acceso a la materia
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM course_staff WHERE course_id = ? AND teacher_id = ?`,
		courseID, teacherID).Scan(&owned); err != nil { // dueño o coprofesor
		return nil, err
	}
	if owned == 0 { // no tiene acceso
		return nil, ErrNotFound
	}
	id, err := randomHex(12) // id nuevo
	if err != nil {
		return nil, err
	}
	g := &Group{ID: id, CourseID: courseID, Name: strings.TrimSpace(name), CreatedAt: time.Now().UTC(), AIMode: AIModeSupervised} // clase nueva en modo supervisado
	// El código es UNIQUE: si por azar ya existe, se genera otro.
	for try := 0; try < 10; try++ {
		if g.JoinCode, err = newJoinCode(); err != nil { // codigo nuevo
			return nil, err
		}
		_, err = s.db.Exec(`INSERT INTO class_groups (id, course_id, name, join_code, created_at) VALUES (?, ?, ?, ?, ?)`,
			g.ID, g.CourseID, g.Name, g.JoinCode, fmtTime(g.CreatedAt))
		if !isUnique(err) { // funciono o fallo por otra razon
			break
		}
	}
	if err != nil {
		return nil, err
	}
	return g, nil
}

// GroupSummary resume una clase para el listado de materias del docente.
type GroupSummary struct {
	ID string `json:"id"` // id de la clase
	Name string `json:"name"` // nombre
	JoinCode string `json:"join_code"` // codigo de ingreso
	StudentCount int `json:"student_count"` // estudiantes
	SubmissionCount int `json:"submission_count"` // entregas oficiales
	CreatedAt time.Time `json:"created_at"` // fecha
	AIMode string `json:"ai_mode"` // modo de IA
}

// CourseSummary es una materia con sus clases.
type CourseSummary struct {
	ID string `json:"id"` // id de la materia
	Name string `json:"name"` // nombre
	CreatedAt time.Time `json:"created_at"` // fecha
	ClosedAt *time.Time `json:"closed_at,omitempty"` // cierre del periodo
	PurgeAt *time.Time `json:"purge_at,omitempty"` // cuando se borran los datos
	Owner bool `json:"owner"` // el profesor es el dueño
	Teachers []CourseTeacher `json:"teachers"` // profesores
	Groups []GroupSummary `json:"groups"` // clases
	RAEs []RAE `json:"raes"` // resultados de aprendizaje
}

// TeacherCourses lista las materias del docente con sus clases.
func (s *Store) TeacherCourses(teacherID string) []CourseSummary {
	out, err := s.teacherCourses(teacherID) // consulta las materias
	if err != nil {
		slog.Error("listar materias", "teacher_id", teacherID, "error", err)
		return []CourseSummary{}
	}
	return out
}

// materias del profesor con profesores, RAE y clases
func (s *Store) teacherCourses(teacherID string) ([]CourseSummary, error) {
	out := []CourseSummary{} // materias
	index := map[string]int{} // posicion de cada materia

	rows, err := s.db.Query(`SELECT id, name, created_at, closed_at, teacher_id = ? FROM courses
		WHERE id IN (SELECT course_id FROM course_staff WHERE teacher_id = ?) ORDER BY created_at`, teacherID, teacherID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var c CourseSummary
		var created string
		var closed sql.NullString
		if err := rows.Scan(&c.ID, &c.Name, &created, &closed, &c.Owner); err != nil {
			rows.Close()
			return nil, err
		}
		c.CreatedAt, c.Groups, c.RAEs = parseTime(created), []GroupSummary{}, []RAE{} // listas vacias
		c.ClosedAt = timePtr(closed) // cierre
		c.PurgeAt = s.purgeDate(c.ClosedAt) // fecha de borrado
		index[c.ID] = len(out)
		out = append(out, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	raes, err := s.teacherRAEs(teacherID) // RAE por materia
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(out)) // ids de las materias
	for i := range out {
		ids[i] = out[i].ID
	}
	teachers, err := courseTeachers(s.db, ids) // profesores por materia
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Teachers = teachers[out[i].ID] // asigna los profesores
	}
	for i := range out {
		if list, ok := raes[out[i].ID]; ok { // asigna los RAE
			out[i].RAEs = list
		}
	}

	// clases de esas materias con sus conteos
	rows, err = s.db.Query(`SELECT g.id, g.course_id, g.name, g.join_code, g.created_at, g.ai_mode,
			(SELECT COUNT(*) FROM group_students gs WHERE gs.group_id = g.id),
			(SELECT COUNT(*) FROM submissions s WHERE s.group_id = g.id AND s.kind = 'official')
		FROM class_groups g JOIN courses c ON c.id = g.course_id
		WHERE c.id IN (SELECT course_id FROM course_staff WHERE teacher_id = ?) ORDER BY g.created_at`, teacherID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var g GroupSummary
		var courseID, created string
		if err := rows.Scan(&g.ID, &courseID, &g.Name, &g.JoinCode, &created, &g.AIMode, &g.StudentCount, &g.SubmissionCount); err != nil {
			return nil, err
		}
		g.CreatedAt = parseTime(created) // fecha
		if i, ok := index[courseID]; ok { // agrega la clase a su materia
			out[i].Groups = append(out[i].Groups, g)
		}
	}
	return out, rows.Err()
}

// GroupStudent es un estudiante dentro de una clase.
type GroupStudent struct {
	ID string `json:"id"` // id del estudiante
	Name string `json:"name"` // nombre
	Email string `json:"email"` // email
	Activity Activity `json:"activity"` // estadisticas de uso
	SubmissionCount int `json:"submission_count"` // entregas oficiales
	LastSubmissionAt *time.Time `json:"last_submission_at,omitempty"` // ultima entrega
	AttemptCount int `json:"attempt_count"` // intentos de compilación
	LastAttemptAt *time.Time `json:"last_attempt_at,omitempty"` // ultimo intento
}

// GroupDetail es una clase con sus estudiantes, para el docente.
type GroupDetail struct {
	ID string `json:"id"` // id de la clase
	Name string `json:"name"` // nombre
	JoinCode string `json:"join_code"` // codigo de ingreso
	CourseID string `json:"course_id"` // materia
	CourseName string `json:"course_name"` // nombre de la materia
	Students []GroupStudent `json:"students"` // estudiantes
	Monitors []GroupMonitor `json:"monitors"` // monitores
	AIMode string `json:"ai_mode"` // modo de IA
	ClosedAt *time.Time `json:"closed_at,omitempty"` // cierre del periodo
	PurgeAt *time.Time `json:"purge_at,omitempty"` // fecha de borrado
}

// ownedGroup devuelve la clase si pertenece a una materia del docente.
// Si no, ErrNotFound: no se revela que la clase existe.
func (s *Store) ownedGroup(q querier, teacherID, groupID string) (*GroupDetail, error) {
	g := &GroupDetail{ID: groupID, Students: []GroupStudent{}, Monitors: []GroupMonitor{}} // listas vacias
	var closed sql.NullString // cierre que puede ser NULL
	err := q.QueryRow(`SELECT g.name, g.join_code, c.id, c.name, g.ai_mode, c.closed_at
		FROM class_groups g JOIN courses c ON c.id = g.course_id
		WHERE g.id = ? AND c.id IN (SELECT course_id FROM course_staff WHERE teacher_id = ?)`, groupID, teacherID).Scan(&g.Name, &g.JoinCode, &g.CourseID, &g.CourseName, &g.AIMode, &closed) // solo si el profesor tiene acceso
	if errors.Is(err, sql.ErrNoRows) { // no es suya
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	g.ClosedAt = timePtr(closed) // cierre
	g.PurgeAt = s.purgeDate(g.ClosedAt) // fecha de borrado
	return g, nil
}

// GroupForTeacher devuelve el detalle de una clase del docente.
func (s *Store) GroupForTeacher(teacherID, groupID string) (*GroupDetail, error) {
	g, err := s.ownedGroup(s.db, teacherID, groupID) // la clase debe ser del profesor
	if err != nil {
		return nil, err
	}
	return g, s.fillGroup(g) // agrega estudiantes y monitores
}

// completa los monitores y los estudiantes con sus conteos de entregas e intentos
func (s *Store) fillGroup(g *GroupDetail) error {
	monitors, err := s.groupMonitors(g.ID) // monitores
	if err != nil {
		return err
	}
	g.Monitors = monitors // los asigna
	rows, err := s.db.Query(`SELECT u.id, u.name, u.email, u.compiles, u.feedbacks, u.last_active_at,
			COUNT(s.id) FILTER (WHERE s.kind = 'official'), MAX(CASE WHEN s.kind = 'official' THEN s.created_at END),
			COUNT(s.id) FILTER (WHERE s.kind = 'attempt'),  MAX(CASE WHEN s.kind = 'attempt'  THEN s.created_at END)
		FROM group_students gs
		JOIN users u ON u.id = gs.student_id
		LEFT JOIN submissions s ON s.group_id = gs.group_id AND s.student_id = gs.student_id
		WHERE gs.group_id = ?
		GROUP BY u.id`, g.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var st GroupStudent
		var lastActive, lastSub, lastAttempt sql.NullString // fechas que pueden ser NULL
		if err := rows.Scan(&st.ID, &st.Name, &st.Email, &st.Activity.Compiles, &st.Activity.Feedbacks, &lastActive,
			&st.SubmissionCount, &lastSub, &st.AttemptCount, &lastAttempt); err != nil {
			return err
		}
		if t := timePtr(lastActive); t != nil { // ultima actividad
			st.Activity.LastActiveAt = *t
		}
		st.LastSubmissionAt, st.LastAttemptAt = timePtr(lastSub), timePtr(lastAttempt) // fechas
		g.Students = append(g.Students, st) // agrega el estudiante
	}
	if err := rows.Err(); err != nil {
		return err
	}
	// Se ordena en Go: lower() de SQLite no entiende tildes ("Ángela").
	sort.Slice(g.Students, func(i, j int) bool {
		return strings.ToLower(g.Students[i].Name) < strings.ToLower(g.Students[j].Name)
	})
	return nil
}

// kindFilter traduce "official" (por defecto), "attempt" o "all" a una condición SQL.
func kindFilter(kind string) string {
	switch kind {
	case "all": // sin filtro
		return ""
	case KindAttempt: // solo intentos
		return ` AND s.kind = 'attempt'`
	default: // solo entregas oficiales
		return ` AND s.kind = 'official'`
	}
}

// GroupSubmissions lista los registros de una clase del docente (opcionalmente de un
// estudiante). kind: "official" (por defecto), "attempt" o "all".
func (s *Store) GroupSubmissions(teacherID, groupID, studentID, kind string) ([]SubmissionMeta, error) {
	if _, err := s.ownedGroup(s.db, teacherID, groupID); err != nil { // la clase debe ser del profesor
		return nil, err
	}
	return s.groupSubmissions(groupID, studentID, kind)
}

// entregas de una clase con filtros, la mas nueva primero
func (s *Store) groupSubmissions(groupID, studentID, kind string) ([]SubmissionMeta, error) {
	query := `SELECT ` + metaCols + ` FROM submissions s WHERE s.group_id = ?` // consulta base
	args := []any{groupID} // argumentos
	if studentID != "" { // filtra por estudiante
		query += ` AND s.student_id = ?`
		args = append(args, studentID)
	}
	query += kindFilter(kind) + ` ORDER BY s.created_at DESC` // filtra por tipo y ordena

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SubmissionMeta{} // lista vacia en vez de nil
	for rows.Next() {
		m, err := scanMeta(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// SubmissionForTeacher devuelve un envío completo si es de una clase del docente.
func (s *Store) SubmissionForTeacher(teacherID, submissionID string) (*Submission, error) {
	sub, err := scanSubmission(s.db.QueryRow(`SELECT `+metaCols+`, `+contentCols+`
		FROM submissions s
		JOIN class_groups g ON g.id = s.group_id
		JOIN courses c ON c.id = g.course_id
		WHERE s.id = ? AND c.id IN (SELECT course_id FROM course_staff WHERE teacher_id = ?)`, submissionID, teacherID))
	if errors.Is(err, sql.ErrNoRows) { // no es de sus clases
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return sub, s.withTests(sub, true) // con todos los datos de los casos
}

// ---------- Estudiante ----------

// StudentGroup es una clase vista por el estudiante.
type StudentGroup struct {
	ID string `json:"id"` // id de la clase
	Name string `json:"name"` // nombre
	CourseName string `json:"course_name"` // materia
	TeacherName string `json:"teacher_name"` // profesor
	AIMode string `json:"ai_mode"` // modo de IA
	Evaluation *OpenEvaluation `json:"evaluation,omitempty"` // evaluacion abierta
	ClosedAt *time.Time `json:"closed_at,omitempty"` // cierre del periodo
}

// columnas de una clase vista por el estudiante
const studentGroupSelect = `SELECT g.id, g.name, c.name, t.name, g.ai_mode, c.closed_at
	FROM class_groups g
	JOIN courses c ON c.id = g.course_id
	JOIN users t ON t.id = c.teacher_id`

// JoinGroup inscribe al estudiante en la clase con ese código (idempotente).
func (s *Store) JoinGroup(studentID, code string) (*StudentGroup, error) {
	var groupID string
	err := s.db.QueryRow(`SELECT id FROM class_groups WHERE join_code = ?`, NormalizeJoinCode(code)).Scan(&groupID) // busca la clase por codigo
	if errors.Is(err, sql.ErrNoRows) { // codigo incorrecto
		return nil, ErrInvalidCode
	}
	if err != nil {
		return nil, err
	}
	if closed, err := courseClosed(s.db, groupID); err != nil || closed { // no se inscribe en materias cerradas
		if err == nil {
			err = ErrCourseClosed
		}
		return nil, err
	}
	var monitoring int // si es monitor de la misma materia
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM group_monitors gm
		JOIN class_groups mg ON mg.id = gm.group_id
		JOIN class_groups g ON g.course_id = mg.course_id
		WHERE g.id = ? AND gm.monitor_id = ?`, groupID, studentID).Scan(&monitoring); err != nil { // busca en todas las clases de la materia
		return nil, err
	}
	if monitoring > 0 { // no puede ser estudiante y monitor
		return nil, ErrMonitorOfCourse
	}
	if _, err := s.db.Exec(`INSERT INTO group_students (group_id, student_id, joined_at) VALUES (?, ?, ?)
		ON CONFLICT DO NOTHING`, groupID, studentID, fmtTime(time.Now())); err != nil { // si ya estaba inscrito no pasa nada
		return nil, err
	}
	var sg StudentGroup
	var closed sql.NullString
	if err := s.db.QueryRow(studentGroupSelect+` WHERE g.id = ?`, groupID).
		Scan(&sg.ID, &sg.Name, &sg.CourseName, &sg.TeacherName, &sg.AIMode, &closed); err != nil { // datos de la clase
		return nil, err
	}
	sg.ClosedAt = timePtr(closed) // cierre
	return &sg, nil
}

// StudentGroups lista las clases del estudiante.
func (s *Store) StudentGroups(studentID string) []StudentGroup {
	out, err := s.studentGroups(studentID) // consulta las clases
	if err != nil {
		slog.Error("listar clases del estudiante", "student_id", studentID, "error", err)
		return []StudentGroup{}
	}
	return out
}

// clases del estudiante con su evaluacion abierta si la hay
func (s *Store) studentGroups(studentID string) ([]StudentGroup, error) {
	rows, err := s.db.Query(studentGroupSelect+`
		JOIN group_students gs ON gs.group_id = g.id
		WHERE gs.student_id = ?`, studentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []StudentGroup{} // lista vacia en vez de nil
	for rows.Next() {
		var sg StudentGroup
		var closed sql.NullString
		if err := rows.Scan(&sg.ID, &sg.Name, &sg.CourseName, &sg.TeacherName, &sg.AIMode, &closed); err != nil {
			return nil, err
		}
		sg.ClosedAt = timePtr(closed) // cierre
		out = append(out, sg)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close() // cierra antes de las siguientes consultas
	for i := range out { // evaluacion abierta de cada clase
		if out[i].Evaluation, err = openEvaluation(s.db, `a.group_id = ?`, out[i].ID); err != nil {
			return nil, err
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CourseName+out[i].Name < out[j].CourseName+out[j].Name }) // ordena por materia y clase
	return out, nil
}

// indica si el estudiante esta inscrito en la clase
func isEnrolled(q querier, studentID, groupID string) (bool, error) {
	var n int
	err := q.QueryRow(`SELECT COUNT(*) FROM group_students WHERE group_id = ? AND student_id = ?`, groupID, studentID).Scan(&n)
	return n > 0, err
}

// IsEnrolled indica si el estudiante pertenece a la clase.
func (s *Store) IsEnrolled(studentID, groupID string) bool {
	ok, err := isEnrolled(s.db, studentID, groupID) // consulta la inscripcion
	return err == nil && ok
}

// ErrDuplicateAttempt indica que el intento es idéntico al anterior del estudiante (no se guarda).
var ErrDuplicateAttempt = errors.New("intento repetido")

// hash del codigo y la entrada para comparar intentos
func codeHash(code, stdin string) string {
	sum := sha256.Sum256([]byte(code + "\x00" + stdin)) // separador nulo para que no se mezclen
	return hex.EncodeToString(sum[:])
}

// AddSubmission guarda una entrega oficial o un intento (sub.Kind). Rellena ID y CreatedAt.
// Un intento idéntico al anterior del mismo estudiante en la clase devuelve ErrDuplicateAttempt.
func (s *Store) AddSubmission(sub *Submission) error {
	if sub.Kind != KindAttempt { // sin tipo es oficial
		sub.Kind = KindOfficial
	}
	id, err := randomHex(12) // id nuevo
	if err != nil {
		return err
	}
	sub.ID = id // asigna el id
	sub.CreatedAt = time.Now().UTC() // fecha
	sub.CodeHash = codeHash(sub.Code, sub.Stdin) // hash para detectar repetidos
	sub.Lines = strings.Count(strings.TrimRight(sub.Code, "\n"), "\n") + 1 // cuenta las lineas
	sub.HasAIFeedback = strings.TrimSpace(sub.AIFeedback) != "" || strings.TrimSpace(sub.AIFeedbackInf) != "" // si vio retroalimentacion de la IA

	// Inscripción, deduplicación e inserción en una sola transacción.
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() // no hace nada si ya hubo Commit

	ok, err := isEnrolled(tx, sub.StudentID, sub.GroupID) // debe estar inscrito
	if err != nil {
		return err
	}
	if !ok { // no esta inscrito
		return ErrNotEnrolled
	}
	if closed, err := courseClosed(tx, sub.GroupID); err != nil || closed { // la materia debe estar abierta
		if err == nil {
			err = ErrCourseClosed
		}
		return err
	}
	if !sub.IsAttempt() && sub.AssignmentID != "" { // las entregas oficiales respetan el plazo
		if err := checkDeadline(tx, sub.AssignmentID, sub.GroupID, sub.CreatedAt); err != nil {
			return err
		}
	}
	if sub.IsAttempt() { // los intentos repetidos no se guardan
		var last string // hash del ultimo intento
		err := tx.QueryRow(`SELECT code_hash FROM submissions
			WHERE kind = 'attempt' AND student_id = ? AND group_id = ?
			ORDER BY created_at DESC LIMIT 1`, sub.StudentID, sub.GroupID).Scan(&last)
		if err == nil && last == sub.CodeHash { // igual al anterior
			return ErrDuplicateAttempt
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	if _, err := tx.Exec(`INSERT INTO submissions (id, kind, group_id, assignment_id, student_id, created_at,
			success, run_error, exit_code, lines, has_ai_feedback, error_summary, code_hash,
			code, stdin, compiler_output, program_output, ai_feedback, ai_feedback_informal)
		VALUES (?, ?, ?, NULLIF(?, ''), ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sub.ID, sub.Kind, sub.GroupID, sub.AssignmentID, sub.StudentID, fmtTime(sub.CreatedAt),
		sub.Success, sub.RunError, sub.ExitCode, sub.Lines, sub.HasAIFeedback, sub.ErrorSummary, sub.CodeHash,
		sub.Code, sub.Stdin, sub.CompilerOutput, sub.ProgramOutput, sub.AIFeedback, sub.AIFeedbackInf); err != nil {
		return err
	}
	if sub.AssignmentID != "" && len(sub.Tests) > 0 { // guarda los resultados de los casos
		if err := saveTestResults(tx, sub.ID, sub.Tests); err != nil {
			return err
		}
		for _, r := range sub.Tests { // cuenta cuantos paso
			sub.TestsTotal++
			if r.Passed {
				sub.TestsPassed++
			}
		}
	}
	if !sub.IsAttempt() { // las entregas oficiales entran a la cola de la IA
		if err := enqueueJob(tx, sub.ID, sub.CreatedAt); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// StudentSubmission es un envío propio visto por el estudiante.
type StudentSubmission struct {
	SubmissionMeta // datos de la entrega
	GroupName string `json:"group_name"` // clase
	CourseName string `json:"course_name"` // materia
	AssignmentTitle string `json:"assignment_title,omitempty"` // taller
	MonitorAnnotations int `json:"monitor_annotations,omitempty"` // marcas enviadas por monitores
	Review *StudentReview `json:"review,omitempty"` // solo si el profesor ya la devolvió
	MonitorFeedback []MonitorFeedback `json:"monitor_feedback,omitempty"` // comentarios de monitores
	Questions []Question `json:"questions,omitempty"` // preguntas hechas
}

// StudentSubmissions lista las últimas entregas oficiales del estudiante, con la
// revisión que le devolvió su profesor (nunca la propuesta de la IA).
func (s *Store) StudentSubmissions(studentID string, limit int) []StudentSubmission {
	out, err := s.studentSubmissions(studentID, KindOfficial, limit) // consulta las entregas
	if err != nil {
		slog.Error("listar entregas del estudiante", "student_id", studentID, "error", err)
		return []StudentSubmission{}
	}
	return out
}

// entregas del estudiante con su revision devuelta, comentarios, preguntas y niveles
func (s *Store) studentSubmissions(studentID, kind string, limit int) ([]StudentSubmission, error) {
	rows, err := s.db.Query(`SELECT `+metaCols+`, g.name, c.name, COALESCE(a.title, ''),
			(SELECT COUNT(*) FROM code_annotations n JOIN users nu ON nu.id = n.author_id
				WHERE n.submission_id = s.id AND nu.role = 'monitor' AND n.sent_at IS NOT NULL),
			r.feedback, r.grade, r.returned_at, r.ai_at, COALESCE(r.feedback_origin, ''), COALESCE(rt.name, ''),
			COALESCE((SELECT fr.understood FROM feedback_ratings fr WHERE fr.submission_id = s.id AND fr.student_id = s.student_id), '')
		FROM submissions s
		JOIN class_groups g ON g.id = s.group_id
		JOIN courses c ON c.id = g.course_id
		LEFT JOIN assignments a ON a.id = s.assignment_id
		LEFT JOIN reviews r ON r.submission_id = s.id AND r.status = 'returned'
		LEFT JOIN users rt ON rt.id = r.teacher_id
		WHERE s.student_id = ? AND s.kind = ?
		ORDER BY s.created_at DESC LIMIT ?`, studentID, kind, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []StudentSubmission{} // lista vacia en vez de nil
	for rows.Next() {
		var ss StudentSubmission
		var feedback, returnedAt, aiAt sql.NullString // datos de la revision que pueden ser NULL
		var grade sql.NullFloat64 // nota
		var origin, teacherName, understood string // origen, profesor y si entendio
		m, err := scanMeta(rows, &ss.GroupName, &ss.CourseName, &ss.AssignmentTitle, &ss.MonitorAnnotations, &feedback, &grade, &returnedAt, &aiAt, &origin, &teacherName, &understood) // datos y columnas extra
		if err != nil {
			return nil, err
		}
		ss.SubmissionMeta = m // datos de la entrega
		if feedback.Valid { // tiene revision devuelta
			ss.Review = &StudentReview{Feedback: feedback.String, Grade: floatPtr(grade),
				ReturnedAt: timePtr(returnedAt), AIAssisted: aiAt.Valid, Origin: origin, TeacherName: teacherName, Understood: understood}
		}
		out = append(out, ss)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close() // cierra antes de las siguientes consultas
	ids := make([]string, len(out)) // ids de las entregas
	for i := range out {
		ids[i] = out[i].ID
	}
	notes, err := s.monitorFeedback(ids) // comentarios de monitores
	if err != nil {
		return nil, err
	}
	levels, err := s.returnedRAELevels(ids) // niveles por RAE
	if err != nil {
		return nil, err
	}
	questions, err := s.questionsFor(ids) // preguntas
	if err != nil {
		return nil, err
	}
	for i := range out { // une todo a cada entrega
		out[i].MonitorFeedback = notes[out[i].ID]
		out[i].Questions = questions[out[i].ID]
		if out[i].Review != nil { // solo las devueltas tienen niveles y puntajes
			out[i].Review.RAEs = levels[out[i].ID]
			if out[i].Review.Criteria, err = reviewCriteria(s.db, out[i].ID); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// StudentProcess reúne el proceso de un estudiante en una clase del docente para analizarlo:
// sus intentos y entregas más recientes (completos, del más antiguo al más reciente).
func (s *Store) StudentProcess(teacherID, groupID, studentID string, limit int) (string, []Submission, error) {
	if _, err := s.ownedGroup(s.db, teacherID, groupID); err != nil { // la clase debe ser del profesor
		return "", nil, err
	}
	var name string
	err := s.db.QueryRow(`SELECT u.name FROM group_students gs JOIN users u ON u.id = gs.student_id
		WHERE gs.group_id = ? AND gs.student_id = ?`, groupID, studentID).Scan(&name) // el estudiante debe estar en la clase
	if errors.Is(err, sql.ErrNoRows) { // no esta inscrito
		return "", nil, ErrNotFound
	}
	if err != nil {
		return "", nil, err
	}

	rows, err := s.db.Query(`SELECT `+metaCols+`, `+contentCols+` FROM submissions s
		WHERE s.group_id = ? AND s.student_id = ?
		ORDER BY s.created_at DESC LIMIT ?`, groupID, studentID, limit)
	if err != nil {
		return "", nil, err
	}
	defer rows.Close()
	out := []Submission{} // entregas completas
	for rows.Next() {
		sub, err := scanSubmission(rows) // lee cada una
		if err != nil {
			return "", nil, err
		}
		out = append(out, *sub)
	}
	if err := rows.Err(); err != nil {
		return "", nil, err
	}
	// Se pidieron los más recientes; el análisis los quiere del más antiguo al más reciente.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 { // invierte el orden
		out[i], out[j] = out[j], out[i]
	}
	return name, out, nil
}
