package auth

import (
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const AuditCourseCloned = "materia_copiada" // accion de la bitacora al copiar una materia

// adjunto que se copia con su id viejo y nuevo
type cloneFile struct {
	oldID, newID, name, contentType string // ids, nombre y tipo
	size int64 // tamaño
}

// taller que se copia al nuevo periodo
type cloneAssignment struct {
	oldID, newID, groupID, title, statement, rubric string // datos del taller, sin fechas porque el periodo cambia
	allowLate, evaluation bool // politica de entrega
	penalty sql.NullFloat64 // descuento por tardia
	files []cloneFile // adjuntos
}

// copia un archivo a una ruta nueva
func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // falla si ya existe
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in) // copia el contenido
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}

// copia una materia para el siguiente periodo con clases, talleres, casos, rubricas, RAE y ejemplos pero sin estudiantes ni entregas
func (s *Store) CloneCourse(teacherID, courseID, name string, closeOld bool) (string, error) {
	var oldName string // nombre de la materia original
	var review, batch, feedback sql.NullFloat64 // metas de tiempos de la materia
	err := s.db.QueryRow(`SELECT name, review_minutes_max, batch_hours_max, feedback_hours_max FROM courses
		WHERE id = ? AND id IN (SELECT course_id FROM course_staff WHERE teacher_id = ?)`, courseID, teacherID).
		Scan(&oldName, &review, &batch, &feedback) // solo si el profesor tiene acceso
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	if name = strings.TrimSpace(name); name == "" { // sin nombre se usa el original con (copia)
		name = oldName + " (copia)"
	}

	rows, err := s.db.Query(`SELECT a.id, a.group_id, a.title, a.statement, a.rubric, a.allow_late, a.late_penalty, a.evaluation
		FROM assignments a JOIN class_groups g ON g.id = a.group_id WHERE g.course_id = ? ORDER BY a.created_at`, courseID)
	if err != nil {
		return "", err
	}
	var assignments []*cloneAssignment // talleres a copiar
	for rows.Next() {
		a := &cloneAssignment{} // taller nuevo
		if err := rows.Scan(&a.oldID, &a.groupID, &a.title, &a.statement, &a.rubric, &a.allowLate, &a.penalty, &a.evaluation); err != nil {
			rows.Close()
			return "", err
		}
		if a.newID, err = randomHex(12); err != nil { // id del taller copiado
			rows.Close()
			return "", err
		}
		assignments = append(assignments, a) // agrega a la lista
	}
	rows.Close() // cierra antes de hacer otras consultas
	if err := rows.Err(); err != nil {
		return "", err
	}

	var dirs []string // carpetas creadas, para borrarlas si algo falla
	fail := func(err error) (string, error) { // deshace las carpetas creadas
		for _, d := range dirs {
			os.RemoveAll(d)
		}
		return "", err
	}
	for _, a := range assignments { // primero se copian los adjuntos en disco
		frows, err := s.db.Query(`SELECT id, name, size, content_type FROM assignment_files WHERE assignment_id = ? ORDER BY position`, a.oldID) // adjuntos del taller
		if err != nil {
			return fail(err)
		}
		for frows.Next() {
			var f cloneFile
			if err := frows.Scan(&f.oldID, &f.name, &f.size, &f.contentType); err != nil {
				frows.Close()
				return fail(err)
			}
			if f.newID, err = randomHex(12); err != nil { // id nuevo del adjunto
				frows.Close()
				return fail(err)
			}
			a.files = append(a.files, f)
		}
		frows.Close()
		if len(a.files) == 0 { // sin adjuntos no hace falta carpeta
			continue
		}
		dir := s.assignmentDir(a.newID) // carpeta del taller nuevo
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fail(err)
		}
		dirs = append(dirs, dir) // la recuerda por si hay que borrarla
		for _, f := range a.files {
			if err := copyFile(filepath.Join(s.assignmentDir(a.oldID), f.oldID), filepath.Join(dir, f.newID)); err != nil { // copia el archivo
				return fail(err)
			}
		}
	}

	tx, err := s.db.Begin() // luego todo lo de la base en una transaccion
	if err != nil {
		return fail(err)
	}
	defer tx.Rollback()
	newID, err := randomHex(12) // id de la materia nueva
	if err != nil {
		return fail(err)
	}
	now := fmtTime(time.Now()) // fecha de creacion
	if _, err := tx.Exec(`INSERT INTO courses (id, teacher_id, name, created_at, review_minutes_max, batch_hours_max, feedback_hours_max)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, newID, teacherID, name, now, review, batch, feedback); err != nil { // materia nueva con las mismas metas
		return fail(err)
	}
	if _, err := tx.Exec(`INSERT INTO course_teachers (course_id, teacher_id, added_at)
		SELECT ?, teacher_id, ? FROM course_staff WHERE course_id = ? AND teacher_id != ?`, newID, now, courseID, teacherID); err != nil { // copia los coprofesores
		return fail(err)
	}
	if _, err := tx.Exec(`INSERT INTO course_raes (id, course_id, code, description, position, created_at)
		SELECT substr(md5(random()::text || clock_timestamp()::text), 1, 24), ?, code, description, position, ? FROM course_raes WHERE course_id = ?`, newID, now, courseID); err != nil { // copia los RAE con ids nuevos
		return fail(err)
	}

	groups := map[string]string{} // id viejo de clase a id nuevo
	grows, err := tx.Query(`SELECT id, name, ai_mode FROM class_groups WHERE course_id = ? ORDER BY created_at`, courseID) // clases de la materia
	if err != nil {
		return fail(err)
	}
	type group struct{ oldID, name, mode string } // datos de una clase
	var oldGroups []group
	for grows.Next() {
		var g group
		if err := grows.Scan(&g.oldID, &g.name, &g.mode); err != nil {
			grows.Close()
			return fail(err)
		}
		oldGroups = append(oldGroups, g)
	}
	grows.Close()
	for _, g := range oldGroups { // crea cada clase en la materia nueva
		id, err := randomHex(12)
		if err != nil {
			return fail(err)
		}
		for try := 0; try < 10; try++ { // reintenta si el codigo de ingreso ya existe
			code, cerr := newJoinCode() // codigo de ingreso nuevo
			if cerr != nil {
				return fail(cerr)
			}
			_, err = tx.Exec(`INSERT INTO class_groups (id, course_id, name, join_code, created_at, ai_mode) VALUES (?, ?, ?, ?, ?, ?)`,
				id, newID, g.name, code, now, g.mode)
			if !isUnique(err) { // funciono o fallo por otra razon
				break
			}
		}
		if err != nil {
			return fail(err)
		}
		groups[g.oldID] = id // recuerda la equivalencia
		if _, err := tx.Exec(`INSERT INTO group_examples (group_id, example_id, added_at)
			SELECT ?, example_id, ? FROM group_examples WHERE group_id = ?`, id, now, g.oldID); err != nil { // copia los ejemplos activos
			return fail(err)
		}
		if err := logAudit(tx, teacherID, AuditCourseCloned, id, "", "Copiada de "+quoted(oldName)); err != nil { // registra la copia en la bitacora de la clase nueva
			return fail(err)
		}
	}

	for _, a := range assignments { // crea cada taller en su clase nueva
		if _, err := tx.Exec(`INSERT INTO assignments (id, group_id, title, statement, rubric, created_at, allow_late, late_penalty, evaluation)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, a.newID, groups[a.groupID], a.title, a.statement, a.rubric, now, a.allowLate, a.penalty, a.evaluation); err != nil { // sin fecha limite, el profesor la pone en el nuevo periodo
			return fail(err)
		}
		for i, f := range a.files { // registra los adjuntos copiados
			if _, err := tx.Exec(`INSERT INTO assignment_files (id, assignment_id, name, size, content_type, position) VALUES (?, ?, ?, ?, ?, ?)`,
				f.newID, a.newID, f.name, f.size, f.contentType, i); err != nil {
				return fail(err)
			}
		}
		for _, stmt := range []string{ // copia casos de prueba y criterios con ids nuevos
			`INSERT INTO assignment_tests (id, assignment_id, position, name, stdin, expected, match, hidden)
				SELECT substr(md5(random()::text || clock_timestamp()::text), 1, 24), ?, position, name, stdin, expected, match, hidden FROM assignment_tests WHERE assignment_id = ?`,
			`INSERT INTO assignment_criteria (id, assignment_id, position, name, points)
				SELECT substr(md5(random()::text || clock_timestamp()::text), 1, 24), ?, position, name, points FROM assignment_criteria WHERE assignment_id = ?`,
		} {
			if _, err := tx.Exec(stmt, a.newID, a.oldID); err != nil { // ejecuta cada copia
				return fail(err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fail(err)
	}
	if closeOld { // si se pidio, cierra la materia vieja
		if _, err := s.CloseCourse(teacherID, courseID); err != nil {
			return newID, err
		}
	}
	return newID, nil
}
