package auth

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

// tipos de aviso y limites
const (
	NoticeReviewReturned = "revision_devuelta" // el profesor devolvio la revision
	NoticeReviewUpdated = "revision_actualizada" // cambio una revision ya devuelta
	NoticeQuestionAnswered = "pregunta_respondida" // respondieron una pregunta
	NoticeQuestionAsked = "pregunta_nueva" // un estudiante pregunto
	NoticeMonitorFeedback = "comentario_monitor" // un monitor comento
	NoticeAnnotations = "marcas_monitor" // un monitor marco el codigo
	NoticeResetCode = "codigo_restablecimiento" // el profesor genero un codigo de contraseña
	NoticeCoTeacher = "profesor_agregado" // agregaron al profesor a una materia
	notificationsShown = 30 // avisos que se muestran en la campana
	maxNoticeTitle = 200 // caracteres maximos del texto
)

// aviso de la campana
type Notification struct {
	ID int64 `json:"id"` // numero
	Kind string `json:"kind"` // tipo
	Title string `json:"title"` // texto
	Link string `json:"link,omitempty"` // pagina a la que lleva
	CreatedAt time.Time `json:"created_at"` // fecha
	ReadAt *time.Time `json:"read_at,omitempty"` // cuando se leyo
}

// avisos del usuario para la campana
type NotificationList struct {
	Items []Notification `json:"items"` // ultimos avisos
	Unread int `json:"unread"` // sin leer
	Email bool `json:"email"` // recibe avisos por correo
}

// aviso que falta enviar por correo
type PendingEmail struct {
	ID int64 // numero del aviso
	UserID string // destinatario
	Name string // nombre
	Email string // correo
	Title string // texto
	Link string // enlace
}

// crea un aviso para un usuario dentro de la misma transaccion de la accion
func notify(q querier, userID, kind, title, link string) error {
	if userID == "" { // sin destinatario no hay aviso
		return nil
	}
	_, err := q.Exec(`INSERT INTO notifications (user_id, kind, title, link, created_at) VALUES (?, ?, ?, ?, ?)`,
		userID, kind, truncateText(title, maxNoticeTitle), link, fmtTime(time.Now()))
	return err
}

// estudiante, profesor y taller de una entrega para armar avisos
func submissionNotice(q querier, submissionID string) (studentID, teacherID, title string, err error) {
	err = q.QueryRow(`SELECT s.student_id, c.teacher_id, COALESCE(a.title, '')
		FROM submissions s
		JOIN class_groups g ON g.id = s.group_id
		JOIN courses c ON c.id = g.course_id
		LEFT JOIN assignments a ON a.id = s.assignment_id
		WHERE s.id = ?`, submissionID).Scan(&studentID, &teacherID, &title)
	if errors.Is(err, sql.ErrNoRows) { // la entrega no existe
		err = ErrNotFound
	}
	return
}

// avisa al dueño de una entrega con un texto que nombra el taller
func notifyStudent(q querier, submissionID, kind, prefix string) error {
	studentID, _, title, err := submissionNotice(q, submissionID) // dueño y taller
	if err != nil {
		return err
	}
	if title == "" { // entrega sin taller
		return notify(q, studentID, kind, prefix+" tu entrega.", "/historial")
	}
	return notify(q, studentID, kind, prefix+" la entrega de "+quoted(title)+".", "/historial")
}

// ultimos avisos del usuario y cuantos tiene sin leer
func (s *Store) Notifications(userID string) (*NotificationList, error) {
	out := &NotificationList{Items: []Notification{}} // lista vacia en vez de nil
	if err := s.db.QueryRow(`SELECT email_notifications, (SELECT COUNT(*) FROM notifications WHERE user_id = ? AND read_at IS NULL)
		FROM users WHERE id = ?`, userID, userID).Scan(&out.Email, &out.Unread); err != nil { // preferencia de correo y no leidos
		if errors.Is(err, sql.ErrNoRows) { // el usuario no existe
			return nil, ErrNotFound
		}
		return nil, err
	}
	rows, err := s.db.Query(`SELECT id, kind, title, link, created_at, read_at FROM notifications
		WHERE user_id = ? ORDER BY id DESC LIMIT ?`, userID, notificationsShown)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var n Notification
		var created string
		var read sql.NullString
		if err := rows.Scan(&n.ID, &n.Kind, &n.Title, &n.Link, &created, &read); err != nil {
			return nil, err
		}
		n.CreatedAt, n.ReadAt = parseTime(created), timePtr(read) // fechas
		out.Items = append(out.Items, n)
	}
	return out, rows.Err()
}

// marca avisos como leidos, sin ids marca todos
func (s *Store) MarkNotificationsRead(userID string, ids []int64) error {
	now := fmtTime(time.Now()) // hora de lectura
	if len(ids) == 0 { // marcar todos
		_, err := s.db.Exec(`UPDATE notifications SET read_at = ? WHERE user_id = ? AND read_at IS NULL`, now, userID)
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range ids { // solo los indicados y del usuario
		if _, err := tx.Exec(`UPDATE notifications SET read_at = ? WHERE id = ? AND user_id = ? AND read_at IS NULL`, now, id, userID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// activa o desactiva los avisos por correo
func (s *Store) SetEmailNotifications(userID string, on bool) error {
	return affected(s.db.Exec(`UPDATE users SET email_notifications = ? WHERE id = ?`, on, userID))
}

// avisos sin leer ni enviar dentro de la ventana de tiempo, agrupados por usuario
func (s *Store) PendingEmails(createdBefore, createdAfter time.Time, limit int) ([]PendingEmail, error) {
	rows, err := s.db.Query(`SELECT n.id, n.user_id, u.name, u.email, n.title, n.link
		FROM notifications n JOIN users u ON u.id = n.user_id
		WHERE n.emailed_at IS NULL AND n.read_at IS NULL AND u.email_notifications = 1
			AND n.created_at <= ? AND n.created_at >= ?
		ORDER BY n.user_id, n.id LIMIT ?`, fmtTime(createdBefore), fmtTime(createdAfter), limit) // ordenados por usuario para mandar un solo correo a cada uno
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PendingEmail
	for rows.Next() {
		var p PendingEmail
		if err := rows.Scan(&p.ID, &p.UserID, &p.Name, &p.Email, &p.Title, &p.Link); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// marca avisos como enviados por correo
func (s *Store) MarkEmailed(ids []int64) error {
	if len(ids) == 0 { // nada que marcar
		return nil
	}
	args := []any{fmtTime(time.Now())} // primero la fecha
	for _, id := range ids { // luego cada id
		args = append(args, id)
	}
	_, err := s.db.Exec(`UPDATE notifications SET emailed_at = ? WHERE id IN (?`+strings.Repeat(", ?", len(ids)-1)+`)`, args...) // un ? por id
	return err
}
