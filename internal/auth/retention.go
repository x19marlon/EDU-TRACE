package auth

import (
	"database/sql"
	"errors"
	"time"
)

// plazos de conservacion de datos
const (
	DefaultRetention = 180 * 24 * time.Hour // 6 meses despues de cerrar el periodo
	noticeRetention = 90 * 24 * time.Hour // los avisos duran 3 meses
	aiRequestRetention = 365 * 24 * time.Hour // los registros de IA duran un año
	AuditCourseClosed = "periodo_cerrado" // accion de la bitacora
	AuditCourseReopened = "periodo_reabierto" // accion de la bitacora
	NoticeCourseClosed = "materia_cerrada" // tipo de aviso
)

var ErrCourseClosed = errors.New("esta materia ya cerró su periodo: no recibe entregas ni inscripciones") // materia cerrada

// cuanto se borro en una pasada
type PurgeReport struct {
	Courses int // materias
	Accounts int // cuentas inactivas
	Notifications int64 // avisos
	AIRequests int64 // registros de IA
	Sessions int64 // sesiones vencidas
	Outbox int64 // eventos del outbox ya entregados
}

// indica si no se borro nada
func (r PurgeReport) Empty() bool {
	return r.Courses == 0 && r.Accounts == 0 && r.Notifications == 0 && r.AIRequests == 0 && r.Sessions == 0 && r.Outbox == 0
}

// fija el plazo de conservacion, nunca negativo
func (s *Store) SetRetention(d time.Duration) { s.retention = max(d, 0) }

// fecha en que se borraran los datos de una materia cerrada, nil si no se borran
func (s *Store) purgeDate(closed *time.Time) *time.Time {
	if closed == nil || s.retention == 0 { // abierta o sin borrado
		return nil
	}
	t := closed.Add(s.retention) // cierre mas el plazo
	return &t
}

// indica si la materia de la clase esta cerrada
func courseClosed(q querier, groupID string) (bool, error) {
	var closed sql.NullString
	err := q.QueryRow(`SELECT c.closed_at FROM class_groups g JOIN courses c ON c.id = g.course_id WHERE g.id = ?`, groupID).Scan(&closed)
	if errors.Is(err, sql.ErrNoRows) { // la clase no existe
		return false, ErrNotFound
	}
	return closed.Valid, err // cerrada si tiene fecha de cierre
}

// fecha en formato dia/mes/año
func dateText(t time.Time) string { return t.In(time.Local).Format("02/01/2006") }

// cierra el periodo de una materia, lo registra y avisa a los estudiantes, devuelve la fecha de borrado
func (s *Store) CloseCourse(teacherID, courseID string) (*time.Time, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var name string
	var closed sql.NullString // fecha de cierre actual
	err = tx.QueryRow(`SELECT name, closed_at FROM courses WHERE id = ? AND id IN (SELECT course_id FROM course_staff WHERE teacher_id = ?) FOR UPDATE`, courseID, teacherID).Scan(&name, &closed) // la materia debe ser del profesor, y la fila queda bloqueada hasta cerrar
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if closed.Valid { // ya estaba cerrada
		return s.purgeDate(timePtr(closed)), nil
	}
	now := fmtTime(time.Now()) // fecha de cierre con la misma precision que guarda la base
	purge := s.purgeDate(&now) // fecha de borrado
	if _, err := tx.Exec(`UPDATE courses SET closed_at = ? WHERE id = ?`, fmtTime(now), courseID); err != nil { // marca el cierre
		return nil, err
	}
	detail, notice := "Cerró el periodo", "La materia "+quoted(name)+" cerró su periodo." // textos para bitacora y aviso
	if purge != nil { // agrega la fecha de borrado
		detail += "; los datos se borran el " + dateText(*purge)
		notice += " Tus entregas se borrarán el " + dateText(*purge) + "; si quieres conservarlas, descarga tus datos en «Mi cuenta»."
	}
	groups, err := queryIDs(tx, `SELECT id FROM class_groups WHERE course_id = ?`, courseID) // clases de la materia
	if err != nil {
		return nil, err
	}
	for _, g := range groups { // registra el cierre en cada clase
		if err := logAudit(tx, teacherID, AuditCourseClosed, g, "", detail); err != nil {
			return nil, err
		}
	}
	// estudiantes de la materia
	students, err := queryIDs(tx, `SELECT DISTINCT gs.student_id FROM group_students gs
		JOIN class_groups g ON g.id = gs.group_id WHERE g.course_id = ?`, courseID)
	if err != nil {
		return nil, err
	}
	for _, id := range students { // avisa a cada uno
		if err := notify(tx, id, NoticeCourseClosed, notice, "/cuenta"); err != nil {
			return nil, err
		}
	}
	return purge, tx.Commit()
}

// reabre una materia cerrada y cancela el borrado
func (s *Store) ReopenCourse(teacherID, courseID string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := affected(tx.Exec(`UPDATE courses SET closed_at = NULL WHERE id = ? AND id IN (SELECT course_id FROM course_staff WHERE teacher_id = ?) AND closed_at IS NOT NULL`, courseID, teacherID)); err != nil { // solo si estaba cerrada y es del profesor
		return err
	}
	groups, err := queryIDs(tx, `SELECT id FROM class_groups WHERE course_id = ?`, courseID) // clases de la materia
	if err != nil {
		return err
	}
	for _, g := range groups { // registra la reapertura
		if err := logAudit(tx, teacherID, AuditCourseReopened, g, "", "Reabrió el periodo; ya no se borrarán los datos"); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// borra una materia vencida con sus adjuntos
func (s *Store) purgeCourse(courseID string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ids, err := queryIDs(tx, `SELECT a.id FROM assignments a JOIN class_groups g ON g.id = a.group_id WHERE g.course_id = ?`, courseID) // talleres para borrar sus adjuntos
	if err != nil {
		return err
	}
	if err := affected(tx.Exec(`DELETE FROM courses WHERE id = ?`, courseID)); err != nil { // borrado en cascada
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.removeAssignmentDirs(ids) // borra los archivos
	return nil
}

// borra una cuenta inactiva
func (s *Store) purgeAccount(userID string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := deleteUser(tx, userID); err != nil {
		return err
	}
	return tx.Commit()
}

// borra materias vencidas, cuentas inactivas sin clases, avisos y registros viejos y sesiones vencidas
func (s *Store) Purge(now time.Time) (PurgeReport, error) {
	var r PurgeReport
	if s.retention == 0 { // borrado desactivado
		return r, nil
	}
	cutoff := fmtTime(now.Add(-s.retention)) // limite de antiguedad
	courses, err := queryIDs(s.db, `SELECT id FROM courses WHERE closed_at IS NOT NULL AND closed_at <= ?`, cutoff) // materias cerradas hace mas del plazo
	if err != nil {
		return r, err
	}
	for _, id := range courses { // borra cada una
		if err := s.purgeCourse(id); err != nil {
			return r, err
		}
		r.Courses++
	}
	// estudiantes y monitores inactivos que ya no estan en ninguna clase
	accounts, err := queryIDs(s.db, `SELECT u.id FROM users u
		WHERE u.role IN ('student', 'monitor') AND COALESCE(u.last_active_at, u.created_at) <= ?
			AND NOT EXISTS (SELECT 1 FROM group_students gs WHERE gs.student_id = u.id)
			AND NOT EXISTS (SELECT 1 FROM group_monitors gm WHERE gm.monitor_id = u.id)`, cutoff)
	if err != nil {
		return r, err
	}
	for _, id := range accounts { // borra cada cuenta
		if err := s.purgeAccount(id); err != nil {
			return r, err
		}
		r.Accounts++
	}
	for _, del := range []struct { // borrados simples con su plazo
		count *int64
		query string
		before time.Time
	}{
		{&r.Notifications, `DELETE FROM notifications WHERE created_at <= ?`, now.Add(-noticeRetention)}, // avisos viejos
		{&r.AIRequests, `DELETE FROM ai_requests WHERE at <= ?`, now.Add(-aiRequestRetention)}, // registros de IA viejos
		{&r.Sessions, `DELETE FROM sessions WHERE expires_at <= ?`, now}, // sesiones vencidas
		{&r.Outbox, `DELETE FROM outbox WHERE sent_at IS NOT NULL AND sent_at <= ?`, now.Add(-noticeRetention)}, // eventos del outbox ya entregados
	} {
		res, err := s.db.Exec(del.query, fmtTime(del.before)) // ejecuta el borrado
		if err != nil {
			return r, err
		}
		if *del.count, err = res.RowsAffected(); err != nil { // guarda cuantas filas se borraron
			return r, err
		}
	}
	return r, nil
}
