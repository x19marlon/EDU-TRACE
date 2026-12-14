package auth

import (
	"database/sql"
	"errors"
	"strings"
	"time"
	"github.com/marlon/edu-trace/internal/model"
)

const PrivacyVersion = "2026-11" // version vigente de la politica de datos, si cambia se pide aceptarla de nuevo

var ErrOwnsCourses = errors.New("primero elimina tus materias y sal de las que compartes con otros profesores: al borrar la cuenta se borrarían las entregas de tus estudiantes") // un profesor con materias no puede borrar su cuenta

// guarda que el usuario acepto la politica vigente
func (s *Store) RecordConsent(userID string) (time.Time, error) {
	now := time.Now().UTC()
	return now, affected(s.db.Exec(`UPDATE users SET consent_at = ?, consent_version = ? WHERE id = ?`, fmtTime(now), PrivacyVersion, userID))
}

// indica si acepto la version vigente de la politica
func (u *User) ConsentCurrent() bool {
	return u.ConsentAt != nil && u.ConsentVersion == PrivacyVersion
}

// cambia el nombre del usuario
func (s *Store) UpdateName(userID, name string) error {
	return affected(s.db.Exec(`UPDATE users SET name = ? WHERE id = ?`, strings.TrimSpace(name), userID))
}

// borra la cuenta del usuario si la contraseña es correcta
func (s *Store) DeleteAccount(userID, password string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var hash string
	err = tx.QueryRow(`SELECT password_hash FROM users WHERE id = ?`, userID).Scan(&hash) // hash actual
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if !CheckPassword(password, hash) { // contraseña incorrecta
		return ErrInvalidCredentials
	}
	var courses int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM course_staff WHERE teacher_id = ?`, userID).Scan(&courses); err != nil { // materias donde es profesor
		return err
	}
	if courses > 0 { // tiene materias
		return ErrOwnsCourses
	}
	if err := deleteUser(tx, userID); err != nil { // borra la cuenta y sus datos
		return err
	}
	return tx.Commit()
}

// borra un usuario conservando la bitacora con el nombre anonimizado
func deleteUser(q querier, userID string) error {
	for _, stmt := range []string{ // la bitacora y las respuestas quedan sin nombre
		`UPDATE audit_log SET actor_name = 'Cuenta eliminada' WHERE actor_id = ?`,
		`UPDATE review_questions SET answered_by_name = 'Cuenta eliminada' WHERE answered_by = ?`,
	} {
		if _, err := q.Exec(stmt, userID); err != nil {
			return err
		}
	}
	if err := affected(q.Exec(`DELETE FROM users WHERE id = ?`, userID)); err != nil { // el borrado en cascada elimina sesiones, entregas y avisos	
		return err
	}
	return enqueue(q, model.TopicUserDeleted, model.UserDeletedEvent{UserID: userID}, time.Now()) // el servicio de avisos borra lo suyo en la misma transaccion
}

// datos de la cuenta en la exportacion de datos personales
type ExportProfile struct {
	Name string `json:"nombre"` // nombre
	Email string `json:"email"` // email
	Role Role `json:"rol"` // rol
	CreatedAt time.Time `json:"cuenta_creada"` // fecha de registro
	ConsentAt *time.Time `json:"autorizacion_tratamiento,omitempty"` // fecha del consentimiento
	ConsentVersion string `json:"version_politica_aceptada,omitempty"` // version aceptada
	Activity Activity `json:"actividad"` // estadisticas de uso
}

// entrega con todo lo relacionado
type ExportSubmission struct {
	Submission // la entrega
	Review *StudentReview `json:"revision_del_profesor,omitempty"` // revision devuelta
	MonitorFeedback []MonitorFeedback `json:"retroalimentacion_de_monitores,omitempty"` // comentarios de monitores
	Annotations []Annotation `json:"marcas_enviadas,omitempty"` // marcas enviadas
	Questions []Question `json:"preguntas,omitempty"` // preguntas hechas
}

// valoracion de una retroalimentacion
type ExportRating struct {
	At time.Time `json:"fecha"` // fecha
	Kind string `json:"retroalimentacion"` // tipo de retroalimentacion
	Understood string `json:"entendio"` // si la entendio
	Comment string `json:"comentario,omitempty"` // comentario
}

// clase en la que participa
type ExportClass struct {
	Course string `json:"materia"` // materia
	Group string `json:"clase"` // clase
	Role string `json:"participacion"` // como participa
}

// exportacion completa de los datos personales del usuario
type DataExport struct {
	GeneratedAt time.Time `json:"generado"` // fecha de la exportacion
	PolicyVersion string `json:"version_politica"` // politica vigente
	Profile ExportProfile `json:"perfil"` // cuenta
	Classes []ExportClass `json:"clases"` // clases
	Submissions []ExportSubmission `json:"entregas_e_intentos,omitempty"` // entregas e intentos
	Ratings []ExportRating `json:"valoraciones,omitempty"` // valoraciones
	MonitorFeedback []MonitorFeedback `json:"retroalimentacion_escrita,omitempty"` // comentarios que escribio como monitor
	Notifications []Notification `json:"avisos,omitempty"` // avisos
}

// arma la exportacion de datos personales del usuario segun su rol
func (s *Store) ExportData(u *User) (*DataExport, error) {
	out := &DataExport{GeneratedAt: time.Now().UTC(), PolicyVersion: PrivacyVersion, Classes: []ExportClass{}} // exportacion vacia
	var created string
	var consent sql.NullString
	err := s.db.QueryRow(`SELECT name, email, role, created_at, consent_at, consent_version, compiles, feedbacks FROM users WHERE id = ?`, u.ID).
		Scan(&out.Profile.Name, &out.Profile.Email, &out.Profile.Role, &created, &consent, &out.Profile.ConsentVersion,
			&out.Profile.Activity.Compiles, &out.Profile.Activity.Feedbacks) // datos de la cuenta
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	out.Profile.CreatedAt, out.Profile.ConsentAt = parseTime(created), timePtr(consent) // fechas

	// clases como estudiante, monitor o profesor
	rows, err := s.db.Query(`SELECT c.name, g.name, 'estudiante' FROM group_students gs
			JOIN class_groups g ON g.id = gs.group_id JOIN courses c ON c.id = g.course_id WHERE gs.student_id = ?
		UNION ALL SELECT c.name, g.name, 'monitor' FROM group_monitors gm
			JOIN class_groups g ON g.id = gm.group_id JOIN courses c ON c.id = g.course_id WHERE gm.monitor_id = ?
		UNION ALL SELECT c.name, g.name, 'profesor' FROM class_groups g
			JOIN courses c ON c.id = g.course_id WHERE c.id IN (SELECT course_id FROM course_staff WHERE teacher_id = ?)`, u.ID, u.ID, u.ID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var c ExportClass
		if err := rows.Scan(&c.Course, &c.Group, &c.Role); err != nil {
			rows.Close()
			return nil, err
		}
		out.Classes = append(out.Classes, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if u.IsLearner() { // estudiantes y monitores tienen entregas y valoraciones
		if out.Submissions, err = s.exportSubmissions(u); err != nil {
			return nil, err
		}
		if out.Ratings, err = s.exportRatings(u.ID); err != nil {
			return nil, err
		}
	}
	if u.Role == RoleMonitor { // comentarios que escribio como monitor
		rows, err := s.db.Query(`SELECT f.id, f.submission_id, f.monitor_id, u.name, f.body, f.created_at
			FROM monitor_feedback f JOIN users u ON u.id = f.monitor_id WHERE f.monitor_id = ? ORDER BY f.created_at`, u.ID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var f MonitorFeedback
			var at string
			if err := rows.Scan(&f.ID, &f.SubmissionID, &f.MonitorID, &f.MonitorName, &f.Body, &at); err != nil {
				return nil, err
			}
			f.CreatedAt = parseTime(at) // fecha
			out.MonitorFeedback = append(out.MonitorFeedback, f)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	if out.Notifications, err = exportNotifications(s.db, u.ID); err != nil { // avisos
		return nil, err
	}
	return out, nil
}

// todos los avisos del usuario, lo usa la exportacion cuando los avisos estan en la base del core
func (s *Store) ExportNotifications(userID string) ([]Notification, error) {
	return exportNotifications(s.db, userID)
}

// todos los avisos del usuario
func exportNotifications(q querier, userID string) ([]Notification, error) {
	rows, err := q.Query(`SELECT id, kind, title, link, created_at, read_at FROM notifications WHERE user_id = ? ORDER BY id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Notification
	for rows.Next() {
		var n Notification
		var created string
		var read sql.NullString
		if err := rows.Scan(&n.ID, &n.Kind, &n.Title, &n.Link, &created, &read); err != nil {
			return nil, err
		}
		n.CreatedAt, n.ReadAt = parseTime(created), timePtr(read) // fechas
		out = append(out, n)
	}
	return out, rows.Err()
}

// todas las entregas del usuario con revisiones, comentarios, marcas y preguntas
func (s *Store) exportSubmissions(u *User) ([]ExportSubmission, error) {
	rows, err := s.db.Query(`SELECT `+metaCols+`, `+contentCols+` FROM submissions s
		WHERE s.student_id = ? ORDER BY s.created_at`, u.ID)
	if err != nil {
		return nil, err
	}
	var list []ExportSubmission
	for rows.Next() {
		sub, err := scanSubmission(rows) // lee la entrega completa
		if err != nil {
			rows.Close() // cierra antes de hacer otras consultas
			return nil, err
		}
		list = append(list, ExportSubmission{Submission: *sub})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	reviews, err := s.studentSubmissions(u.ID, KindOfficial, 100000) // entregas oficiales con revisiones, sin limite practico
	if err != nil {
		return nil, err
	}
	byID := map[string]StudentSubmission{} // revisiones por entrega
	for _, r := range reviews {
		byID[r.ID] = r
	}
	for i := range list { // completa cada entrega
		if err := s.withTests(&list[i].Submission, false); err != nil { // casos de prueba
			return nil, err
		}
		if r, ok := byID[list[i].ID]; ok { // tiene revision
			list[i].Review, list[i].MonitorFeedback, list[i].Questions = r.Review, r.MonitorFeedback, r.Questions
		}
		if list[i].Kind == KindOfficial { // solo las oficiales tienen marcas
			list[i].Annotations = s.AnnotationsFor(u, list[i].ID)
		}
	}
	return list, nil
}

// valoraciones del estudiante
func (s *Store) exportRatings(studentID string) ([]ExportRating, error) {
	rows, err := s.db.Query(`SELECT at, kind, understood, comment FROM feedback_ratings WHERE student_id = ? ORDER BY at`, studentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ExportRating
	for rows.Next() {
		var r ExportRating
		var at string
		if err := rows.Scan(&at, &r.Kind, &r.Understood, &r.Comment); err != nil {
			return nil, err
		}
		r.At = parseTime(at) // fecha
		out = append(out, r)
	}
	return out, rows.Err()
}
