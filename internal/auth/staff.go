package auth

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

// acciones de la bitacora sobre coprofesores
const (
	AuditTeacherAdded = "profesor_agregado" // agrego un profesor
	AuditTeacherRemoved = "profesor_retirado" // retiro un profesor
)

// errores al compartir una materia
var (
	ErrTeacherNotFound = errors.New("no hay una cuenta de profesor con ese email; pídele que se registre como profesor") // el email no es de un profesor
	ErrAlreadyTeacher = errors.New("esa persona ya es profesora de la materia") // ya esta en la materia
)

// profesor de una materia
type CourseTeacher struct {
	ID string `json:"id"` // id
	Name string `json:"name"` // nombre
	Email string `json:"email"` // email
	Owner bool `json:"owner"` // es el dueño de la materia
}

// dueño y nombre de una materia
func courseOwner(q querier, courseID string) (string, string, error) {
	var owner, name string
	err := q.QueryRow(`SELECT teacher_id, name FROM courses WHERE id = ?`, courseID).Scan(&owner, &name)
	if errors.Is(err, sql.ErrNoRows) { // no existe
		return "", "", ErrNotFound
	}
	return owner, name, err
}

// registra la accion en la bitacora de cada clase de la materia
func logCourseAudit(q querier, actorID, courseID, action, detail string) error {
	groups, err := queryIDs(q, `SELECT id FROM class_groups WHERE course_id = ?`, courseID) // clases de la materia
	if err != nil {
		return err
	}
	for _, g := range groups {
		if err := logAudit(q, actorID, action, g, "", detail); err != nil {
			return err
		}
	}
	return nil
}

// el dueño comparte la materia con otro profesor y se le avisa
func (s *Store) AddCoTeacher(ownerID, courseID, email string) (*CourseTeacher, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	owner, course, err := courseOwner(tx, courseID) // dueño de la materia
	if err != nil {
		return nil, err
	}
	if owner != ownerID { // solo el dueño puede agregar
		return nil, ErrNotFound
	}
	t := &CourseTeacher{}
	err = tx.QueryRow(`SELECT id, name, email FROM users WHERE email = ? AND role = 'teacher'`, normalizeEmail(email)).Scan(&t.ID, &t.Name, &t.Email) // busca la cuenta de profesor
	if errors.Is(err, sql.ErrNoRows) { // no existe o no es profesor
		return nil, ErrTeacherNotFound
	}
	if err != nil {
		return nil, err
	}
	if t.ID == owner { // es el mismo dueño
		return nil, ErrAlreadyTeacher
	}
	res, err := tx.Exec(`INSERT INTO course_teachers (course_id, teacher_id, added_at) VALUES (?, ?, ?) ON CONFLICT DO NOTHING`,
		courseID, t.ID, fmtTime(time.Now()))
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 { // ya estaba agregado
		return nil, ErrAlreadyTeacher
	}
	if err := logCourseAudit(tx, ownerID, courseID, AuditTeacherAdded, "Agregó a "+t.Name+" como profesor de la materia"); err != nil { // registra en la bitacora
		return nil, err
	}
	if err := notify(tx, t.ID, NoticeCoTeacher, "Ahora eres profesor de la materia "+quoted(course)+".", "/docente"); err != nil { // avisa al nuevo profesor
		return nil, err
	}
	return t, tx.Commit()
}

// el dueño retira a un coprofesor o el coprofesor sale por su cuenta
func (s *Store) RemoveCoTeacher(actorID, courseID, teacherID string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	owner, _, err := courseOwner(tx, courseID) // dueño de la materia
	if err != nil {
		return err
	}
	if actorID != owner && actorID != teacherID { // solo el dueño o el mismo profesor
		return ErrNotFound
	}
	var name string
	if err := tx.QueryRow(`SELECT name FROM users WHERE id = ?`, teacherID).Scan(&name); err != nil { // nombre para la bitacora
		return ErrNotFound
	}
	if err := affected(tx.Exec(`DELETE FROM course_teachers WHERE course_id = ? AND teacher_id = ?`, courseID, teacherID)); err != nil { // lo quita de la materia
		return err
	}
	if _, err := tx.Exec(`UPDATE reviews SET teacher_id = ? WHERE teacher_id = ? AND submission_id IN (
		SELECT s.id FROM submissions s JOIN class_groups g ON g.id = s.group_id WHERE g.course_id = ?)`, owner, teacherID, courseID); err != nil { // sus revisiones pasan al dueño
		return err
	}
	detail := "Retiró a " + name + " de la materia" // texto si lo retiro el dueño
	if actorID == teacherID { // texto si salio por su cuenta
		detail = name + " dejó la materia"
	}
	if err := logCourseAudit(tx, actorID, courseID, AuditTeacherRemoved, detail); err != nil {
		return err
	}
	return tx.Commit()
}

// profesores de varias materias, el dueño primero
func courseTeachers(q querier, courseIDs []string) (map[string][]CourseTeacher, error) {
	out := map[string][]CourseTeacher{} // profesores por materia
	if len(courseIDs) == 0 { // nada que consultar
		return out, nil
	}
	args, ph := inArgs(courseIDs) // argumentos del IN
	rows, err := q.Query(`SELECT st.course_id, u.id, u.name, u.email, u.id = c.teacher_id
		FROM course_staff st JOIN users u ON u.id = st.teacher_id JOIN courses c ON c.id = st.course_id
		WHERE st.course_id IN (`+ph+`) ORDER BY u.id = c.teacher_id DESC, u.name`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var courseID string
		var t CourseTeacher
		if err := rows.Scan(&courseID, &t.ID, &t.Name, &t.Email, &t.Owner); err != nil {
			return nil, err
		}
		out[courseID] = append(out[courseID], t) // agrega a su materia
	}
	return out, rows.Err()
}

// profesores de la materia de una entrega
func courseStaffIDs(q querier, submissionID string) ([]string, error) {
	return queryIDs(q, `SELECT st.teacher_id FROM course_staff st
		JOIN class_groups g ON g.course_id = st.course_id
		JOIN submissions s ON s.group_id = g.id
		WHERE s.id = ?`, submissionID)
}

// avisa a todos los profesores de la materia de una entrega
func staffNotice(q querier, submissionID, kind, title, link string) error {
	ids, err := courseStaffIDs(q, submissionID) // profesores
	if err != nil {
		return err
	}
	for _, id := range ids { // un aviso para cada uno
		if err := notify(q, id, kind, strings.TrimSpace(title), link); err != nil {
			return err
		}
	}
	return nil
}
