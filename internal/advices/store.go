package advices


import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
	"github.com/marlon/edu-trace/internal/mail"
	"github.com/marlon/edu-trace/internal/model"
	_ "modernc.org/sqlite" // driver SQLite en Go puro (sin CGO)
)

// limites de la campana
const (
	shown = 30 // avisos que se muestran en la campana
	retention = 90 * 24 * time.Hour // los avisos duran 3 meses, igual que en el core
	timeLayout = "2006-01-02T15:04:05.000000000Z" // mismo formato que el core, asi los avisos importados se ordenan bien
)

// esquema propio del servicio
const schema = `
CREATE TABLE IF NOT EXISTS recipients (
  user_id TEXT PRIMARY KEY,
  name TEXT NOT NULL DEFAULT '',
  email TEXT NOT NULL DEFAULT '',
  email_on INTEGER NOT NULL DEFAULT 1
);
CREATE TABLE IF NOT EXISTS notifications (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  event_id INTEGER UNIQUE,
  user_id TEXT NOT NULL REFERENCES recipients(user_id) ON DELETE CASCADE,
  kind TEXT NOT NULL,
  title TEXT NOT NULL,
  link TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  read_at TEXT,
  emailed_at TEXT
);
CREATE INDEX IF NOT EXISTS notifications_user ON notifications(user_id, id);
CREATE INDEX IF NOT EXISTS notifications_mail ON notifications(emailed_at, created_at);
`

// base del servicio de avisos: destinatarios y avisos
type Store struct {
	db *sql.DB // conexion a SQLite
}

// abre o crea dir/avisos.db
func OpenStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil { // carpeta solo para el dueño
		return nil, fmt.Errorf("crear directorio de datos: %w", err)
	}
	dsn := "file:" + filepath.Join(dir, "avisos.db") + "?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_txlock=immediate" // mismas opciones que el core
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schema); err != nil { // crea las tablas que falten
		db.Close()
		return nil, fmt.Errorf("crear esquema: %w", err)
	}
	return &Store{db: db}, nil
}

// cierra la base
func (s *Store) Close() error { return s.db.Close() }

// revisa que la base responda
func (s *Store) Ping() error { return s.db.Ping() }

// aplica un evento del outbox del core, repetirlo no duplica nada
func (s *Store) Apply(ctx context.Context, ev Event) error {
	switch ev.Topic {
	case model.TopicNotice: // aviso nuevo
		var n model.NoticeEvent
		if err := json.Unmarshal(ev.Payload, &n); err != nil || n.UserID == "" { // evento dañado, se ignora para no trabar la cola
			slog.Warn("aviso dañado, se ignora", "id", ev.ID, "error", err)
			return nil
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.Exec(`INSERT INTO recipients (user_id, name, email) VALUES (?, ?, ?)
			ON CONFLICT(user_id) DO UPDATE SET name = excluded.name, email = excluded.email`, n.UserID, n.Name, n.Email); err != nil { // guarda o actualiza nombre y correo, la preferencia no se toca
			return err
		}
		if _, err := tx.Exec(`INSERT INTO notifications (event_id, user_id, kind, title, link, created_at) VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(event_id) DO NOTHING`, ev.ID, n.UserID, n.Kind, n.Title, n.Link, fmtTime(n.CreatedAt)); err != nil { // si el core reintenta no se duplica
			return err
		}
		return tx.Commit()
	case model.TopicUserDeleted: // la cuenta se borro en el core
		var d model.UserDeletedEvent
		if err := json.Unmarshal(ev.Payload, &d); err != nil { // evento dañado, se ignora para no trabar la cola
			slog.Warn("borrado de cuenta dañado, se ignora", "id", ev.ID, "error", err)
			return nil
		}
		_, err := s.db.ExecContext(ctx, `DELETE FROM recipients WHERE user_id = ?`, d.UserID) // el borrado en cascada quita sus avisos
		return err
	}
	slog.Warn("evento desconocido, se ignora", "topic", ev.Topic, "id", ev.ID) // un core mas nuevo no debe trabar la cola
	return nil
}

// ultimos avisos del usuario, cuantos tiene sin leer y si recibe correos
func (s *Store) List(userID string) (*model.NotificationList, error) {
	out := &model.NotificationList{Items: []model.Notification{}, Email: true} // sin destinatario guardado el correo viene activo como en el core
	err := s.db.QueryRow(`SELECT email_on FROM recipients WHERE user_id = ?`, userID).Scan(&out.Email)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM notifications WHERE user_id = ? AND read_at IS NULL`, userID).Scan(&out.Unread); err != nil { // sin leer
		return nil, err
	}
	items, err := s.query(`SELECT id, kind, title, link, created_at, read_at FROM notifications WHERE user_id = ? ORDER BY id DESC LIMIT ?`, userID, shown)
	if err != nil {
		return nil, err
	}
	out.Items = append(out.Items, items...)
	return out, nil
}

// todos los avisos del usuario para la exportacion de datos personales
func (s *Store) Export(userID string) ([]model.Notification, error) {
	return s.query(`SELECT id, kind, title, link, created_at, read_at FROM notifications WHERE user_id = ? ORDER BY id`, userID)
}

// lee avisos con las columnas id, kind, title, link, created_at, read_at
func (s *Store) query(q string, args ...any) ([]model.Notification, error) {
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Notification
	for rows.Next() {
		var n model.Notification
		var created string
		var read sql.NullString
		if err := rows.Scan(&n.ID, &n.Kind, &n.Title, &n.Link, &created, &read); err != nil {
			return nil, err
		}
		n.CreatedAt = parseTime(created) // fecha
		if read.Valid { // leido
			t := parseTime(read.String)
			n.ReadAt = &t
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// marca como leidos los avisos dados, sin ids marca todos
func (s *Store) MarkRead(userID string, ids []int64) error {
	now := fmtTime(time.Now())
	if len(ids) == 0 { // todos
		_, err := s.db.Exec(`UPDATE notifications SET read_at = ? WHERE user_id = ? AND read_at IS NULL`, now, userID)
		return err
	}
	args := []any{now, userID} // fecha y dueño, luego los ids
	for _, id := range ids {
		args = append(args, id)
	}
	_, err := s.db.Exec(`UPDATE notifications SET read_at = ? WHERE user_id = ? AND read_at IS NULL AND id IN (?`+strings.Repeat(", ?", len(ids)-1)+`)`, args...) // solo avisos del usuario
	return err
}

// activa o desactiva los avisos por correo del usuario
func (s *Store) SetEmail(userID string, on bool) error {
	_, err := s.db.Exec(`INSERT INTO recipients (user_id, email_on) VALUES (?, ?)
		ON CONFLICT(user_id) DO UPDATE SET email_on = excluded.email_on`, userID, on) // si aun no tenia avisos queda guardada para el primero
	return err
}

// avisos sin leer ni enviar dentro de la ventana de tiempo, agrupados por usuario, cumple mail.Queue
func (s *Store) PendingEmails(createdBefore, createdAfter time.Time, limit int) ([]mail.Pending, error) {
	rows, err := s.db.Query(`SELECT n.id, n.user_id, r.name, r.email, n.title, n.link
		FROM notifications n JOIN recipients r ON r.user_id = n.user_id
		WHERE n.emailed_at IS NULL AND n.read_at IS NULL AND r.email_on = 1 AND r.email != ''
			AND n.created_at <= ? AND n.created_at >= ?
		ORDER BY n.user_id, n.id LIMIT ?`, fmtTime(createdBefore), fmtTime(createdAfter), limit) // ordenados por usuario para mandar un solo correo a cada uno
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []mail.Pending
	for rows.Next() {
		var p mail.Pending
		if err := rows.Scan(&p.ID, &p.UserID, &p.Name, &p.Email, &p.Title, &p.Link); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// marca avisos como enviados por correo, cumple mail.Queue
func (s *Store) MarkEmailed(ids []int64) error {
	if len(ids) == 0 { // nada que marcar
		return nil
	}
	args := []any{fmtTime(time.Now())} // primero la fecha
	for _, id := range ids {
		args = append(args, id)
	}
	_, err := s.db.Exec(`UPDATE notifications SET emailed_at = ? WHERE id IN (?`+strings.Repeat(", ?", len(ids)-1)+`)`, args...)
	return err
}

// borra los avisos de mas de 3 meses y los destinatarios que ya no tienen avisos ni preferencia guardada
func (s *Store) Purge(now time.Time) (int64, error) {
	res, err := s.db.Exec(`DELETE FROM notifications WHERE created_at <= ?`, fmtTime(now.Add(-retention)))
	if err != nil {
		return 0, err
	}
	if _, err := s.db.Exec(`DELETE FROM recipients WHERE email_on = 1 AND NOT EXISTS (SELECT 1 FROM notifications n WHERE n.user_id = recipients.user_id)`); err != nil { // no guarda correos de quien ya no tiene avisos
		return 0, err
	}
	return res.RowsAffected()
}

// copia una sola vez los avisos y preferencias de la base del core, se corre a mano al pasar al servicio
func (s *Store) Import(ctx context.Context, corePath string) (int64, error) {
	conn, err := s.db.Conn(ctx) // ATTACH vale solo para una conexion
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `ATTACH DATABASE ? AS core`, "file:"+corePath+"?mode=ro"); err != nil { // el core solo se lee
		return 0, err
	}
	defer conn.ExecContext(context.Background(), `DETACH DATABASE core`)
	if _, err := conn.ExecContext(ctx, `INSERT INTO recipients (user_id, name, email, email_on)
		SELECT id, name, email, email_notifications FROM core.users
		WHERE id IN (SELECT user_id FROM core.notifications) OR email_notifications = 0
		ON CONFLICT(user_id) DO NOTHING`); err != nil { // solo quien tiene avisos o desactivo el correo
		return 0, err
	}
	res, err := conn.ExecContext(ctx, `INSERT INTO notifications (user_id, kind, title, link, created_at, read_at, emailed_at)
		SELECT user_id, kind, title, link, created_at, read_at, emailed_at FROM core.notifications c
		WHERE NOT EXISTS (SELECT 1 FROM notifications n WHERE n.user_id = c.user_id AND n.created_at = c.created_at AND n.title = c.title)
		ORDER BY c.id`) // correrlo dos veces no duplica
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// fecha a texto en UTC
func fmtTime(t time.Time) string { return t.UTC().Format(timeLayout) }

// texto a fecha
func parseTime(s string) time.Time {
	t, _ := time.Parse(timeLayout, s)
	return t
}