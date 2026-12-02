package auth

import (
	"database/sql"
	"errors"
	"log/slog"
	"sort"
	"strings"
	"time"
)

var ErrAttemptFeedback = errors.New("el monitor solo retroalimenta entregas oficiales") // no se comentan intentos

// clase asignada a un monitor
type MonitorGroup struct {
	ID string `json:"id"` // id de la clase
	Name string `json:"name"` // nombre
	CourseName string `json:"course_name"` // materia
	TeacherName string `json:"teacher_name"` // profesor
	StudentCount int `json:"student_count"` // estudiantes inscritos
	SubmissionCount int `json:"submission_count"` // entregas oficiales
}

// comentario de un monitor sobre una entrega
type MonitorFeedback struct {
	ID string `json:"id"` // identificador
	SubmissionID string `json:"submission_id"` // entrega
	MonitorID string `json:"monitor_id"` // monitor
	MonitorName string `json:"monitor_name"` // nombre del monitor
	Body string `json:"body"` // texto
	CreatedAt time.Time `json:"created_at"` // fecha
}

// clases del monitor, ante error lista vacia
func (s *Store) MonitorGroups(monitorID string) []MonitorGroup {
	out, err := s.monitorGroups(monitorID)
	if err != nil {
		slog.Error("listar clases del monitor", "monitor_id", monitorID, "error", err)
		return []MonitorGroup{}
	}
	return out
}

// consulta las clases asignadas con sus conteos
func (s *Store) monitorGroups(monitorID string) ([]MonitorGroup, error) {
	rows, err := s.db.Query(`SELECT g.id, g.name, c.name, t.name,
			(SELECT COUNT(*) FROM group_students gs WHERE gs.group_id = g.id),
			(SELECT COUNT(*) FROM submissions s WHERE s.group_id = g.id AND s.kind = 'official')
		FROM group_monitors gm
		JOIN class_groups g ON g.id = gm.group_id
		JOIN courses c ON c.id = g.course_id
		JOIN users t ON t.id = c.teacher_id
		WHERE gm.monitor_id = ?`, monitorID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MonitorGroup{} // lista vacia en vez de nil
	for rows.Next() {
		var m MonitorGroup
		if err := rows.Scan(&m.ID, &m.Name, &m.CourseName, &m.TeacherName, &m.StudentCount, &m.SubmissionCount); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CourseName+out[i].Name < out[j].CourseName+out[j].Name }) // ordena por materia y clase
	return out, rows.Err()
}

// devuelve la clase si el monitor esta asignado a ella
func (s *Store) assignedGroup(q querier, monitorID, groupID string) (*GroupDetail, error) {
	g := &GroupDetail{ID: groupID, Students: []GroupStudent{}, Monitors: []GroupMonitor{}} // listas vacias
	err := q.QueryRow(`SELECT g.name, c.id, c.name
		FROM group_monitors gm
		JOIN class_groups g ON g.id = gm.group_id
		JOIN courses c ON c.id = g.course_id
		WHERE gm.group_id = ? AND gm.monitor_id = ?`, groupID, monitorID).Scan(&g.Name, &g.CourseID, &g.CourseName) // solo si esta asignado
	if errors.Is(err, sql.ErrNoRows) { // no es su clase
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return g, nil
}

// detalle de la clase para el monitor, sin emails
func (s *Store) GroupForMonitor(monitorID, groupID string) (*GroupDetail, error) {
	g, err := s.assignedGroup(s.db, monitorID, groupID) // el monitor debe estar asignado
	if err != nil {
		return nil, err
	}
	if err := s.fillGroup(g); err != nil { // estudiantes y monitores
		return nil, err
	}
	for i := range g.Students { // el monitor no ve los emails
		g.Students[i].Email = ""
	}
	for i := range g.Monitors { // tampoco el de otros monitores
		g.Monitors[i].Email = ""
	}
	return g, nil
}

// entregas de una clase del monitor
func (s *Store) MonitorGroupSubmissions(monitorID, groupID, studentID, kind string) ([]SubmissionMeta, error) {
	if _, err := s.assignedGroup(s.db, monitorID, groupID); err != nil { // el monitor debe estar asignado
		return nil, err
	}
	return s.groupSubmissions(groupID, studentID, kind)
}

// talleres de una clase del monitor sin datos de casos ocultos
func (s *Store) MonitorGroupAssignments(monitorID, groupID string) ([]Assignment, error) {
	if _, err := s.assignedGroup(s.db, monitorID, groupID); err != nil { // el monitor debe estar asignado
		return nil, err
	}
	return s.groupAssignments(groupID, false)
}

// entrega completa si es de una clase del monitor
func (s *Store) SubmissionForMonitor(monitorID, submissionID string) (*Submission, error) {
	sub, err := scanSubmission(s.db.QueryRow(`SELECT `+metaCols+`, `+contentCols+`
		FROM submissions s
		JOIN group_monitors gm ON gm.group_id = s.group_id
		WHERE s.id = ? AND gm.monitor_id = ?`, submissionID, monitorID)) // solo de sus clases
	if errors.Is(err, sql.ErrNoRows) { // no es de sus clases
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return sub, s.withTests(sub, false) // casos sin datos de los ocultos
}

// guarda un comentario del monitor y avisa al estudiante
func (s *Store) AddMonitorFeedback(monitorID, submissionID, body string) (*MonitorFeedback, error) {
	f := &MonitorFeedback{SubmissionID: submissionID, MonitorID: monitorID, Body: strings.TrimSpace(body), CreatedAt: time.Now().UTC()} // comentario nuevo
	var kind string // tipo de entrega
	err := s.db.QueryRow(`SELECT s.kind, u.name FROM submissions s
		JOIN group_monitors gm ON gm.group_id = s.group_id
		JOIN users u ON u.id = gm.monitor_id
		WHERE s.id = ? AND gm.monitor_id = ?`, submissionID, monitorID).Scan(&kind, &f.MonitorName) // la entrega debe ser de su clase
	if errors.Is(err, sql.ErrNoRows) { // no es de sus clases
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if kind != KindOfficial { // solo entregas oficiales
		return nil, ErrAttemptFeedback
	}
	if f.ID, err = randomHex(12); err != nil { // id nuevo
		return nil, err
	}
	tx, err := s.db.Begin() // comentario y aviso juntos
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO monitor_feedback (id, submission_id, monitor_id, body, created_at) VALUES (?, ?, ?, ?, ?)`,
		f.ID, f.SubmissionID, f.MonitorID, f.Body, fmtTime(f.CreatedAt)); err != nil {
		return nil, err
	}
	if err := notifyStudent(tx, submissionID, NoticeMonitorFeedback, "Un monitor comentó"); err != nil { // avisa al estudiante
		return nil, err
	}
	return f, tx.Commit()
}

// borra un comentario, el monitor solo los suyos y el profesor los de sus materias
func (s *Store) DeleteMonitorFeedback(u *User, feedbackID string) error {
	switch u.Role {
	case RoleMonitor: // solo los propios
		return affected(s.db.Exec(`DELETE FROM monitor_feedback WHERE id = ? AND monitor_id = ?`, feedbackID, u.ID))
	case RoleTeacher: // cualquiera de entregas de sus materias
		return affected(s.db.Exec(`DELETE FROM monitor_feedback WHERE id = ? AND submission_id IN (
			SELECT s.id FROM submissions s
			JOIN class_groups g ON g.id = s.group_id
			JOIN courses c ON c.id = g.course_id
			WHERE c.id IN (SELECT course_id FROM course_staff WHERE teacher_id = ?))`, feedbackID, u.ID))
	}
	return ErrNotFound
}

// comentarios de monitores de una entrega
func (s *Store) MonitorFeedbackFor(submissionID string) []MonitorFeedback {
	notes, err := s.monitorFeedback([]string{submissionID}) // consulta una sola entrega
	if err != nil {
		slog.Error("cargar retroalimentación del monitor", "submission_id", submissionID, "error", err)
	}
	if notes[submissionID] == nil { // sin comentarios, lista vacia
		return []MonitorFeedback{}
	}
	return notes[submissionID]
}

// cuantos comentarios de monitor tiene cada entrega
func (s *Store) MonitorFeedbackCounts(submissionIDs []string) map[string]int {
	out := map[string]int{} // conteo por entrega
	if len(submissionIDs) == 0 { // nada que consultar
		return out
	}
	args, ph := inArgs(submissionIDs) // argumentos del IN
	rows, err := s.db.Query(`SELECT submission_id, COUNT(*) FROM monitor_feedback
		WHERE submission_id IN (`+ph+`) GROUP BY submission_id`, args...)
	if err != nil {
		slog.Error("contar retroalimentación del monitor", "error", err)
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return out
		}
		out[id] = n // guarda el conteo
	}
	return out
}

// comentarios de monitores agrupados por entrega en orden de fecha
func (s *Store) monitorFeedback(submissionIDs []string) (map[string][]MonitorFeedback, error) {
	out := map[string][]MonitorFeedback{} // comentarios por entrega
	if len(submissionIDs) == 0 { // nada que consultar
		return out, nil
	}
	args, ph := inArgs(submissionIDs) // argumentos del IN
	rows, err := s.db.Query(`SELECT f.id, f.submission_id, f.monitor_id, u.name, f.body, f.created_at
		FROM monitor_feedback f JOIN users u ON u.id = f.monitor_id
		WHERE f.submission_id IN (`+ph+`) ORDER BY f.created_at`, args...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var f MonitorFeedback
		var created string
		if err := rows.Scan(&f.ID, &f.SubmissionID, &f.MonitorID, &f.MonitorName, &f.Body, &created); err != nil {
			return out, err
		}
		f.CreatedAt = parseTime(created) // fecha
		out[f.SubmissionID] = append(out[f.SubmissionID], f) // agrega a su entrega
	}
	return out, rows.Err()
}
