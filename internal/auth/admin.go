package auth

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const MaxAssignmentFiles = 10 // adjuntos maximos por taller

// errores de administracion de clases
var (
	ErrMonitorNotFound = errors.New("no hay una cuenta de monitor con ese email") // el email no es de un monitor
	ErrStudentOfCourse = errors.New("esa persona está inscrita como estudiante en esta materia, así que no puede ser monitor de ella") // no puede ser monitor y estudiante a la vez
	ErrTooManyFiles = fmt.Errorf("máximo %d archivos por taller", MaxAssignmentFiles) // supero el limite de adjuntos
)

// monitor asignado a una clase
type GroupMonitor struct {
	ID string `json:"id"` // identificador de la cuenta
	Name string `json:"name"` // nombre
	Email string `json:"email"` // email
}

// convierte un UPDATE o DELETE que no toco filas en ErrNotFound
func affected(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected() // filas modificadas
	if err != nil {
		return err
	}
	if n == 0 { // no existia o no era del usuario
		return ErrNotFound
	}
	return nil
}

// ejecuta una consulta que devuelve una columna de ids
func queryIDs(q querier, query string, args ...any) ([]string, error) {
	rows, err := q.Query(query, args...) // ejecuta la consulta
	if err != nil {
		return nil, err
	}
	defer rows.Close() // libera las filas al terminar
	var ids []string
	for rows.Next() { // recorre cada fila
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err() // devuelve tambien un error de lectura si lo hubo
}

// arma los argumentos y los signos ? para una condicion IN (...)
func inArgs(ids []string) ([]any, string) {
	args := make([]any, len(ids)) // argumentos para SQL
	for i, id := range ids {
		args[i] = id
	}
	return args, strings.TrimSuffix(strings.Repeat("?, ", len(ids)), ", ") // "?, ?, ?" sin la coma final
}

// borra del disco las carpetas de adjuntos de esos talleres
func (s *Store) removeAssignmentDirs(ids []string) {
	for _, id := range ids {
		os.RemoveAll(s.assignmentDir(id))
	}
}

// guarda los archivos subidos en la carpeta del taller, si uno falla borra los ya escritos
func writeUploads(dir string, files []FileUpload) ([]AssignmentFile, error) {
	out := []AssignmentFile{} // archivos guardados
	undo := func(err error) ([]AssignmentFile, error) { // deshace lo escrito
		for _, f := range out {
			os.Remove(filepath.Join(dir, f.ID))
		}
		return nil, err
	}
	for _, f := range files { // guarda cada archivo
		fid, err := randomHex(12) // nombre aleatorio en disco
		if err != nil {
			return undo(err)
		}
		dst, err := os.OpenFile(filepath.Join(dir, fid), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // archivo nuevo solo para el dueño
		if err != nil {
			return undo(err)
		}
		n, err := io.Copy(dst, f.Body) // copia el contenido
		if cerr := dst.Close(); err == nil {
			err = cerr
		}
		out = append(out, AssignmentFile{ID: fid, Name: safeFileName(f.Name), Size: n, ContentType: f.ContentType}) // el nombre original se limpia
		if err != nil {
			return undo(fmt.Errorf("guardar %q: %w", f.Name, err))
		}
	}
	return out, nil
}

// cambia el nombre de una materia del profesor
func (s *Store) RenameCourse(teacherID, courseID, name string) error {
	return affected(s.db.Exec(`UPDATE courses SET name = ? WHERE id = ? AND id IN (SELECT course_id FROM course_staff WHERE teacher_id = ?)`,
		strings.TrimSpace(name), courseID, teacherID))
}

// borra una materia, solo su dueño, junto con los adjuntos de sus talleres
func (s *Store) DeleteCourse(teacherID, courseID string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// talleres de la materia para borrar sus adjuntos
	ids, err := queryIDs(tx, `SELECT a.id FROM assignments a
		JOIN class_groups g ON g.id = a.group_id
		JOIN courses c ON c.id = g.course_id
		WHERE c.id = ? AND c.id IN (SELECT course_id FROM course_staff WHERE teacher_id = ?)`, courseID, teacherID)
	if err != nil {
		return err
	}
	if err := affected(tx.Exec(`DELETE FROM courses WHERE id = ? AND teacher_id = ?`, courseID, teacherID)); err != nil { // el borrado en cascada elimina clases, talleres y entregas
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.removeAssignmentDirs(ids) // borra los adjuntos despues de confirmar
	return nil
}

// cambia el nombre de una clase
func (s *Store) RenameGroup(teacherID, groupID, name string) error {
	return affected(s.db.Exec(`UPDATE class_groups SET name = ?
		WHERE id = ? AND course_id IN (SELECT course_id FROM course_staff WHERE teacher_id = ?)`,
		strings.TrimSpace(name), groupID, teacherID))
}

// borra una clase y los adjuntos de sus talleres
func (s *Store) DeleteGroup(teacherID, groupID string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := s.ownedGroup(tx, teacherID, groupID); err != nil { // la clase debe ser del profesor
		return err
	}
	ids, err := queryIDs(tx, `SELECT id FROM assignments WHERE group_id = ?`, groupID) // talleres de la clase
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM class_groups WHERE id = ?`, groupID); err != nil { // borra la clase en cascada
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.removeAssignmentDirs(ids) // borra los adjuntos
	return nil
}

// genera un codigo de ingreso nuevo para la clase
func (s *Store) RegenerateJoinCode(teacherID, groupID string) (string, error) {
	if _, err := s.ownedGroup(s.db, teacherID, groupID); err != nil { // la clase debe ser del profesor
		return "", err
	}
	for try := 0; try < 10; try++ { // reintenta si el codigo ya existe
		code, err := newJoinCode() // codigo aleatorio
		if err != nil {
			return "", err
		}
		_, err = s.db.Exec(`UPDATE class_groups SET join_code = ? WHERE id = ?`, code, groupID) // lo guarda
		if err == nil { // funciono
			return code, nil
		}
		if !isUnique(err) { // error distinto a codigo repetido
			return "", err
		}
	}
	return "", errors.New("no se pudo generar un código nuevo")
}

// saca a un estudiante de la clase y borra sus entregas en ella
func (s *Store) RemoveStudent(teacherID, groupID, studentID string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := s.ownedGroup(tx, teacherID, groupID); err != nil { // la clase debe ser del profesor
		return err
	}
	if err := affected(tx.Exec(`DELETE FROM group_students WHERE group_id = ? AND student_id = ?`, groupID, studentID)); err != nil { // quita la inscripcion
		return err
	}
	if _, err := tx.Exec(`DELETE FROM submissions WHERE group_id = ? AND student_id = ?`, groupID, studentID); err != nil { // borra sus entregas en la clase
		return err
	}
	return tx.Commit()
}

// asigna un monitor a la clase por su email
func (s *Store) AddMonitor(teacherID, groupID, email string) (*GroupMonitor, error) {
	if _, err := s.ownedGroup(s.db, teacherID, groupID); err != nil { // la clase debe ser del profesor
		return nil, err
	}
	m := &GroupMonitor{}
	err := s.db.QueryRow(`SELECT id, name, email FROM users WHERE email = ? AND role = 'monitor'`,
		normalizeEmail(email)).Scan(&m.ID, &m.Name, &m.Email) // busca una cuenta de monitor con ese email
	if errors.Is(err, sql.ErrNoRows) { // no existe o no es monitor
		return nil, ErrMonitorNotFound
	}
	if err != nil {
		return nil, err
	}
	var enrolled int // inscripciones del monitor como estudiante en la misma materia
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM group_students gs
		JOIN class_groups sg ON sg.id = gs.group_id
		JOIN class_groups g ON g.course_id = sg.course_id
		WHERE g.id = ? AND gs.student_id = ?`, groupID, m.ID).Scan(&enrolled); err != nil { // busca en todas las clases de la materia
		return nil, err
	}
	if enrolled > 0 { // es estudiante de la materia
		return nil, ErrStudentOfCourse
	}
	if _, err := s.db.Exec(`INSERT INTO group_monitors (group_id, monitor_id, added_at) VALUES (?, ?, ?)
		ON CONFLICT DO NOTHING`, groupID, m.ID, fmtTime(time.Now())); err != nil { // si ya estaba asignado no pasa nada
		return nil, err
	}
	return m, nil
}

// quita un monitor de la clase
func (s *Store) RemoveMonitor(teacherID, groupID, monitorID string) error {
	if _, err := s.ownedGroup(s.db, teacherID, groupID); err != nil {
		return err
	}
	return affected(s.db.Exec(`DELETE FROM group_monitors WHERE group_id = ? AND monitor_id = ?`, groupID, monitorID))
}

// lista los monitores de una clase en el orden en que se asignaron
func (s *Store) groupMonitors(groupID string) ([]GroupMonitor, error) {
	rows, err := s.db.Query(`SELECT u.id, u.name, u.email FROM group_monitors gm
		JOIN users u ON u.id = gm.monitor_id
		WHERE gm.group_id = ? ORDER BY gm.added_at`, groupID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []GroupMonitor{} // lista vacia en vez de nil
	for rows.Next() {
		var m GroupMonitor
		if err := rows.Scan(&m.ID, &m.Name, &m.Email); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// revisa que el taller pertenezca a una materia del profesor
func (s *Store) ownedAssignment(q querier, teacherID, assignmentID string) error {
	var n int
	if err := q.QueryRow(`SELECT COUNT(*) FROM assignments a
		JOIN class_groups g ON g.id = a.group_id
		JOIN courses c ON c.id = g.course_id
		WHERE a.id = ? AND c.id IN (SELECT course_id FROM course_staff WHERE teacher_id = ?)`, assignmentID, teacherID).Scan(&n); err != nil { // cuenta si el profesor es dueño o coprofesor
		return err
	}
	if n == 0 { // no es suyo
		return ErrNotFound
	}
	return nil
}

// edita un taller, sus fechas y sus adjuntos
func (s *Store) UpdateAssignment(teacherID, assignmentID, title, statement, rubric string, dueAt *time.Time, policy AssignmentPolicy, removeFiles []string, files []FileUpload) (*Assignment, error) {
	if err := policy.validate(dueAt); err != nil { // valida la politica de entrega tardia
		return nil, err
	}
	if err := s.ownedAssignment(s.db, teacherID, assignmentID); err != nil { // el taller debe ser del profesor
		return nil, err
	}
	dir := s.assignmentDir(assignmentID) // carpeta de adjuntos
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	written, err := writeUploads(dir, files) // guarda primero los archivos nuevos
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*Assignment, error) { // si algo falla se borran los archivos nuevos
		for _, f := range written {
			os.Remove(filepath.Join(dir, f.ID))
		}
		return nil, err
	}

	tx, err := s.db.Begin()
	if err != nil {
		return fail(err)
	}
	defer tx.Rollback()
	if err := s.ownedAssignment(tx, teacherID, assignmentID); err != nil { // se vuelve a revisar dentro de la transaccion
		return fail(err)
	}
	if _, err := tx.Exec(`UPDATE assignments SET title = ?, statement = ?, rubric = ?, due_at = ?,
			allow_late = ?, late_until = ?, late_penalty = ?, evaluation = ? WHERE id = ?`,
		strings.TrimSpace(title), strings.TrimSpace(statement), strings.TrimSpace(rubric), fmtTimePtr(dueAt),
		policy.AllowLate, fmtTimePtr(policy.LateUntil), floatArg(policy.LatePenalty), policy.Evaluation, assignmentID); err != nil {
		return fail(err)
	}
	var removed []string // adjuntos que se quitaron
	if len(removeFiles) > 0 { // hay adjuntos por quitar
		args, ph := inArgs(removeFiles) // argumentos del IN
		args = append([]any{assignmentID}, args...)
		if removed, err = queryIDs(tx, `SELECT id FROM assignment_files WHERE assignment_id = ? AND id IN (`+ph+`)`, args...); err != nil { // solo los que si son del taller
			return fail(err)
		}
		if _, err := tx.Exec(`DELETE FROM assignment_files WHERE assignment_id = ? AND id IN (`+ph+`)`, args...); err != nil { // los borra de la base
			return fail(err)
		}
	}
	var count, last int // adjuntos actuales y ultima posicion
	if err := tx.QueryRow(`SELECT COUNT(*), COALESCE(MAX(position), -1) FROM assignment_files WHERE assignment_id = ?`,
		assignmentID).Scan(&count, &last); err != nil { // cuenta los que quedan
		return fail(err)
	}
	if count+len(written) > MaxAssignmentFiles { // supera el limite
		return fail(ErrTooManyFiles)
	}
	for i, f := range written { // registra los nuevos al final
		if _, err := tx.Exec(`INSERT INTO assignment_files (id, assignment_id, name, size, content_type, position)
			VALUES (?, ?, ?, ?, ?, ?)`, f.ID, assignmentID, f.Name, f.Size, f.ContentType, last+1+i); err != nil {
			return fail(err)
		}
	}
	a, err := scanAssignment(tx.QueryRow(`SELECT `+assignmentCols+` FROM assignments a WHERE a.id = ?`, assignmentID)) // lee el taller actualizado
	if err != nil {
		return fail(err)
	}
	if err := logAudit(tx, teacherID, AuditAssignmentUpdated, a.GroupID, "", assignmentLabel(a.Title, a.Evaluation)); err != nil { // registra la edicion en la bitacora
		return fail(err)
	}
	if err := tx.Commit(); err != nil {
		return fail(err)
	}
	for _, id := range removed { // borra del disco los adjuntos quitados, ya confirmado el cambio
		os.Remove(filepath.Join(dir, id))
	}
	list := []Assignment{a} // lista de uno para reutilizar las funciones que completan datos
	if err := s.attachFiles(list); err != nil { // adjuntos
		return nil, err
	}
	if err := s.attachCriteria(list); err != nil { // criterios de la rubrica
		return nil, err
	}
	if err := s.attachTests(list, true); err != nil { // casos de prueba incluyendo los ocultos
		return nil, err
	}
	return &list[0], nil
}

// borra un taller, lo registra en la bitacora y borra sus adjuntos
func (s *Store) DeleteAssignment(teacherID, assignmentID string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var groupID, title string // datos para la bitacora
	err = tx.QueryRow(`SELECT a.group_id, a.title FROM assignments a
		JOIN class_groups g ON g.id = a.group_id
		JOIN courses c ON c.id = g.course_id
		WHERE a.id = ? AND c.id IN (SELECT course_id FROM course_staff WHERE teacher_id = ?)`, assignmentID, teacherID).Scan(&groupID, &title) // solo si el profesor tiene acceso
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM assignments WHERE id = ?`, assignmentID); err != nil { // borra en cascada casos y entregas
		return err
	}
	if err := logAudit(tx, teacherID, AuditAssignmentDeleted, groupID, "", quoted(title)); err != nil { // registra el borrado
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.removeAssignmentDirs([]string{assignmentID}) // borra los adjuntos del disco
	return nil
}
