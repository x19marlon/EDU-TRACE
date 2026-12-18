package auth

import (
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/marlon/edu-trace/internal/model"
)

// AssignmentFile es un archivo adjunto a un taller.
type AssignmentFile struct {
	ID string `json:"id"` // nombre aleatorio del archivo en disco
	Name string `json:"name"` // nombre original limpio
	Size int64 `json:"size"` // tamaño en bytes
	ContentType string `json:"content_type"` // tipo de archivo
}

// Assignment es un taller que el profesor deja en una clase.
type Assignment struct {
	ID string `json:"id"` // identificador del taller
	GroupID string `json:"group_id"` // clase a la que pertenece
	Title string `json:"title"` // titulo
	Statement string `json:"statement"` // enunciado
	Rubric string `json:"rubric,omitempty"` // criterios en texto libre
	DueAt *time.Time `json:"due_at,omitempty"` // fecha limite
	CreatedAt time.Time `json:"created_at"` // fecha de creacion
	Files []AssignmentFile `json:"files"` // adjuntos
	AllowLate bool `json:"allow_late"` // acepta entregas tardias
	LateUntil *time.Time `json:"late_until,omitempty"` // hasta cuando acepta tardias
	LatePenalty *float64 `json:"late_penalty,omitempty"` // descuento por entrega tardia
	Evaluation bool `json:"evaluation"` // modo evaluacion sin IA
	Tests []model.TestCase `json:"tests"` // casos de prueba
	Criteria []Criterion `json:"criteria"` // criterios de la rubrica con puntaje
}

// FileUpload es un archivo recibido para guardar en un taller.
type FileUpload struct {
	Name string // nombre del archivo subido
	ContentType string // tipo de archivo
	Body io.Reader // contenido
}

// carpeta en disco donde estaban los adjuntos antes de guardarlos en la base
func (s *Store) assignmentDir(id string) string {
	return filepath.Join(s.dir, "assignments", id)
}

// safeFileName conserva solo el nombre base y quita caracteres de control,
// para mostrarlo y usarlo en Content-Disposition sin riesgos.
func safeFileName(name string) string {
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/")) // quita la ruta, tambien la de Windows
	name = strings.Map(func(r rune) rune { // recorre cada caracter
		if r < 0x20 || r == 0x7f || r == '"' || r == '/' { // caracteres de control, comillas y barras se eliminan
			return -1
		}
		return r
	}, name)
	if name == "" || name == "." || name == ".." { // nombre vacio o peligroso
		name = "archivo"
	}
	if len(name) > 120 { // recorta nombres largos
		name = name[:120]
	}
	return strings.ToValidUTF8(name, "") // evita cortar un caracter a la mitad
}

// CreateAssignment crea un taller en una clase del profesor y guarda sus archivos.
func (s *Store) CreateAssignment(teacherID, groupID, title, statement, rubric string, dueAt *time.Time, policy AssignmentPolicy, files []FileUpload) (*Assignment, error) {
	if err := policy.validate(dueAt); err != nil { // valida la entrega tardia
		return nil, err
	}
	if _, err := s.ownedGroup(s.db, teacherID, groupID); err != nil { // la clase debe ser del profesor
		return nil, err
	}
	id, err := randomHex(12) // identificador nuevo
	if err != nil {
		return nil, err
	}
	a := &Assignment{
		ID: id, GroupID: groupID,
		Title: strings.TrimSpace(title), Statement: strings.TrimSpace(statement), Rubric: strings.TrimSpace(rubric),
		DueAt: dueAt, CreatedAt: time.Now().UTC(), Files: []AssignmentFile{}, Tests: []model.TestCase{}, Criteria: []Criterion{},
		AllowLate: policy.AllowLate, LateUntil: policy.LateUntil, LatePenalty: policy.LatePenalty, Evaluation: policy.Evaluation,
	}

	written, err := readUploads(files) // lee los archivos
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*Assignment, error) { return nil, err } // la transaccion deshace todo
	for _, f := range written {
		a.Files = append(a.Files, f.AssignmentFile) // datos de cada adjunto
	}

	// El taller y sus archivos se registran juntos o no se registra nada.
	tx, err := s.db.Begin() // inicia la transaccion
	if err != nil {
		return fail(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO assignments (id, group_id, title, statement, rubric, due_at, created_at, allow_late, late_until, late_penalty, evaluation)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, a.ID, a.GroupID, a.Title, a.Statement, a.Rubric, fmtTimePtr(a.DueAt), fmtTime(a.CreatedAt),
		a.AllowLate, fmtTimePtr(a.LateUntil), floatArg(a.LatePenalty), a.Evaluation); err != nil {
		return fail(err)
	}
	for i, f := range written { // registra cada adjunto con su posicion y su contenido
		if _, err := tx.Exec(`INSERT INTO assignment_files (id, assignment_id, name, size, content_type, position, data)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, f.ID, a.ID, f.Name, f.Size, f.ContentType, i, f.data); err != nil {
			return fail(err)
		}
	}
	if err := logAudit(tx, teacherID, AuditAssignmentCreated, a.GroupID, "", assignmentLabel(a.Title, a.Evaluation)); err != nil { // registra la creacion en la bitacora
		return fail(err)
	}
	if err := tx.Commit(); err != nil {
		return fail(err)
	}
	return a, nil
}

// Columnas de assignments (alias "a"), en el orden que espera scanAssignment.
const assignmentCols = `a.id, a.group_id, a.title, a.statement, a.rubric, a.due_at, a.created_at, a.allow_late, a.late_until, a.late_penalty, a.evaluation`

// lee una fila de taller, extra permite leer columnas adicionales al final
func scanAssignment(sc scanner, extra ...any) (Assignment, error) {
	var a Assignment
	var due, lateUntil sql.NullString // fechas que pueden ser NULL
	var created string // fecha de creacion en texto
	var penalty sql.NullFloat64 // descuento que puede ser NULL
	dest := append([]any{&a.ID, &a.GroupID, &a.Title, &a.Statement, &a.Rubric, &due, &created, &a.AllowLate, &lateUntil, &penalty, &a.Evaluation}, extra...) // destinos en el orden de assignmentCols
	if err := sc.Scan(dest...); err != nil {
		return a, err
	}
	a.DueAt, a.CreatedAt, a.Files, a.Tests, a.Criteria = timePtr(due), parseTime(created), []AssignmentFile{}, []model.TestCase{}, []Criterion{} // listas vacias en vez de nil
	a.LateUntil, a.LatePenalty = timePtr(lateUntil), floatPtr(penalty) // politica de entrega tardia
	return a, nil
}

// texto del taller para la bitacora
func assignmentLabel(title string, evaluation bool) string {
	if evaluation { // avisa si es evaluacion
		return quoted(title) + " (modo evaluación: sin IA)"
	}
	return quoted(title)
}

// attachFiles completa la lista de archivos de cada taller (después de cerrar la
// consulta de talleres, para no tener dos consultas abiertas a la vez).
func (s *Store) attachFiles(list []Assignment) error {
	for i := range list { // una consulta por taller
		rows, err := s.db.Query(`SELECT id, name, size, content_type FROM assignment_files
			WHERE assignment_id = ? ORDER BY position`, list[i].ID)
		if err != nil {
			return err
		}
		for rows.Next() { // cada adjunto
			var f AssignmentFile
			if err := rows.Scan(&f.ID, &f.Name, &f.Size, &f.ContentType); err != nil {
				rows.Close() // cierra antes de salir por error
				return err
			}
			list[i].Files = append(list[i].Files, f) // agrega el adjunto al taller
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	return nil
}

// GroupAssignments lista los talleres de una clase del profesor.
func (s *Store) GroupAssignments(teacherID, groupID string) ([]Assignment, error) {
	if _, err := s.ownedGroup(s.db, teacherID, groupID); err != nil { // la clase debe ser del profesor
		return nil, err
	}
	return s.groupAssignments(groupID, true) // con los casos ocultos completos
}

// talleres de una clase del mas nuevo al mas viejo, full incluye los datos de casos ocultos
func (s *Store) groupAssignments(groupID string, full bool) ([]Assignment, error) {
	rows, err := s.db.Query(`SELECT `+assignmentCols+` FROM assignments a
		WHERE a.group_id = ? ORDER BY a.created_at DESC`, groupID)
	if err != nil {
		return nil, err
	}
	out := []Assignment{} // lista vacia en vez de nil
	for rows.Next() {
		a, err := scanAssignment(rows) // lee cada taller
		if err != nil {
			rows.Close() // cierra la consulta antes de hacer otras
			return nil, err
		}
		out = append(out, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := s.attachFiles(out); err != nil { // adjuntos
		return nil, err
	}
	if err := s.attachCriteria(out); err != nil { // criterios
		return nil, err
	}
	return out, s.attachTests(out, full) // casos de prueba
}

// StudentAssignment es un taller visto por el estudiante.
type StudentAssignment struct {
	Assignment // datos del taller
	GroupName string `json:"group_name"` // nombre de la clase
	CourseName string `json:"course_name"` // nombre de la materia
}

// StudentAssignments lista los talleres de todas las clases del estudiante.
func (s *Store) StudentAssignments(studentID string) []StudentAssignment {
	out, err := s.studentAssignments(studentID) // consulta los talleres
	if err != nil { // ante error se registra y se devuelve lista vacia
		slog.Error("listar talleres del estudiante", "student_id", studentID, "error", err)
		return []StudentAssignment{}
	}
	return out
}

// talleres de todas las clases del estudiante con el nombre de clase y materia
func (s *Store) studentAssignments(studentID string) ([]StudentAssignment, error) {
	rows, err := s.db.Query(`SELECT `+assignmentCols+`, g.name, c.name
		FROM assignments a
		JOIN group_students gs ON gs.group_id = a.group_id
		JOIN class_groups g ON g.id = a.group_id
		JOIN courses c ON c.id = g.course_id
		WHERE gs.student_id = ? ORDER BY a.created_at DESC`, studentID)
	if err != nil {
		return nil, err
	}
	var list []Assignment // talleres leidos
	var names [][2]string // clase y materia de cada taller
	for rows.Next() {
		var groupName, courseName string
		a, err := scanAssignment(rows, &groupName, &courseName) // lee el taller y los dos nombres extra
		if err != nil {
			rows.Close()
			return nil, err
		}
		list = append(list, a)
		names = append(names, [2]string{groupName, courseName})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := s.attachFiles(list); err != nil {
		return nil, err
	}
	if err := s.attachCriteria(list); err != nil {
		return nil, err
	}
	if err := s.attachTests(list, false); err != nil { // casos sin datos de los ocultos
		return nil, err
	}
	out := make([]StudentAssignment, len(list)) // une cada taller con sus nombres
	for i, a := range list {
		out[i] = StudentAssignment{Assignment: a, GroupName: names[i][0], CourseName: names[i][1]}
	}
	return out, nil
}

// visibleAssignment devuelve título y enunciado si el usuario puede ver el taller:
// el profesor dueño de la materia o un estudiante inscrito en la clase.
func (s *Store) visibleAssignment(u *User, assignmentID string) (title, statement, rubric string, err error) {
	err = s.db.QueryRow(`SELECT a.title, a.statement, a.rubric FROM assignments a
		JOIN class_groups g ON g.id = a.group_id
		JOIN courses c ON c.id = g.course_id
		WHERE a.id = ? AND (
			(? = 'teacher' AND c.id IN (SELECT course_id FROM course_staff WHERE teacher_id = ?)) OR
			(? IN ('student', 'monitor') AND EXISTS (SELECT 1 FROM group_students gs
				WHERE gs.group_id = a.group_id AND gs.student_id = ?)) OR
			(? = 'monitor' AND EXISTS (SELECT 1 FROM group_monitors gm
				WHERE gm.group_id = a.group_id AND gm.monitor_id = ?))
		)`, assignmentID, u.Role, u.ID, u.Role, u.ID, u.Role, u.ID).Scan(&title, &statement, &rubric)
	if errors.Is(err, sql.ErrNoRows) { // no puede verlo
		err = ErrNotFound
	}
	return
}

// AssignmentStatement devuelve el enunciado si el usuario puede ver el taller.
func (s *Store) AssignmentStatement(u *User, assignmentID string) (string, error) {
	statement, _, err := s.AssignmentContext(u, assignmentID) // solo el enunciado
	return statement, err
}

// enunciado y criterios del taller para dar contexto a la IA
func (s *Store) AssignmentContext(u *User, assignmentID string) (statement, rubric string, err error) {
	title, body, rubric, err := s.visibleAssignment(u, assignmentID) // revisa el permiso
	if err != nil {
		return "", "", err
	}
	criteria, err := assignmentCriteria(s.db, assignmentID) // criterios con puntaje
	if err != nil {
		return "", "", err
	}
	return title + "\n" + body, criteriaText(rubric, criteria), nil // titulo con enunciado y criterios en texto
}

// AssignmentForGrading devuelve el enunciado y los criterios de un taller de una clase del profesor.
func (s *Store) AssignmentForGrading(teacherID, assignmentID string) (statement, rubric string, err error) {
	var title, body string // titulo y enunciado
	err = s.db.QueryRow(`SELECT a.title, a.statement, a.rubric FROM assignments a
		JOIN class_groups g ON g.id = a.group_id
		JOIN courses c ON c.id = g.course_id
		WHERE a.id = ? AND c.id IN (SELECT course_id FROM course_staff WHERE teacher_id = ?)`, assignmentID, teacherID).Scan(&title, &body, &rubric)
	if errors.Is(err, sql.ErrNoRows) { // no es taller del profesor
		return "", "", ErrNotFound
	}
	if err != nil {
		return "", "", err
	}
	criteria, err := assignmentCriteria(s.db, assignmentID) // criterios con puntaje
	if err != nil {
		return "", "", err
	}
	return title + "\n" + body, criteriaText(rubric, criteria), nil // texto para la IA
}

// AssignmentInGroup indica si el taller pertenece a la clase.
func (s *Store) AssignmentInGroup(assignmentID, groupID string) bool {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM assignments WHERE id = ? AND group_id = ?`, assignmentID, groupID).Scan(&n) // cuenta si coincide
	return err == nil && n > 0
}

// AssignmentFileData devuelve los datos y el contenido de un adjunto si el usuario puede verlo.
func (s *Store) AssignmentFileData(u *User, assignmentID, fileID string) (AssignmentFile, []byte, error) {
	if _, _, _, err := s.visibleAssignment(u, assignmentID); err != nil { // el usuario debe poder ver el taller
		return AssignmentFile{}, nil, err
	}
	f := AssignmentFile{ID: fileID} // datos del adjunto
	var data []byte // contenido
	err := s.db.QueryRow(`SELECT name, size, content_type, data FROM assignment_files WHERE id = ? AND assignment_id = ? AND data IS NOT NULL`,
		fileID, assignmentID).Scan(&f.Name, &f.Size, &f.ContentType, &data) // el adjunto debe ser de ese taller
	if errors.Is(err, sql.ErrNoRows) { // no existe o su archivo se perdio antes de pasarlo a la base
		return AssignmentFile{}, nil, ErrNotFound
	}
	if err != nil {
		return AssignmentFile{}, nil, err
	}
	return f, data, nil
}

// pasa a la base los adjuntos que siguen en disco (de antes de la fase 3). no borra el disco;
// se puede correr las veces que sea, solo toca los que aun no tienen contenido
func (s *Store) importAttachmentFiles() error {
	rows, err := s.db.Query(`SELECT assignment_id, id FROM assignment_files WHERE data IS NULL`)
	if err != nil {
		return err
	}
	type pending struct{ assignmentID, id string } // adjunto sin contenido
	var list []pending
	for rows.Next() {
		var p pending
		if err := rows.Scan(&p.assignmentID, &p.id); err != nil {
			rows.Close()
			return err
		}
		list = append(list, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	moved := 0 // adjuntos pasados
	for _, p := range list {
		data, err := os.ReadFile(filepath.Join(s.assignmentDir(p.assignmentID), p.id)) // archivo viejo en disco
		if err != nil {
			slog.Warn("adjunto sin archivo en disco", "taller", p.assignmentID, "adjunto", p.id, "error", err)
			continue
		}
		if _, err := s.db.Exec(`UPDATE assignment_files SET data = ? WHERE id = ? AND data IS NULL`, data, p.id); err != nil {
			return err
		}
		moved++
	}
	if moved > 0 {
		slog.Info("adjuntos pasados del disco a la base", "adjuntos", moved, "carpeta", filepath.Join(s.dir, "assignments"))
	}
	return nil
}
