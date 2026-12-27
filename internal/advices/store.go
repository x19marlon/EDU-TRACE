package advices


import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"
	"github.com/marlon/edu-trace/internal/mail"
	"github.com/marlon/edu-trace/internal/model"
	"github.com/marlon/edu-trace/internal/pgdb"
	"embed"
)

// limites de la campana
const (
	shown = 30 // avisos que se muestran en la campana
	retention = 90 * 24 * time.Hour // los avisos duran 3 meses, igual que en el core
)

//go:embed migrations/*.sql
var migrations embed.FS // migraciones del servicio embebidas en el binario

// base del servicio de avisos: destinatarios y avisos
type Store struct {
	db *pgdb.DB // conexion a PostgreSQL
}

// conecta con la base de avisos del dsn y crea las tablas que falten
func OpenStore(dsn string) (*Store, error) {
	db, err := pgdb.Open(dsn) // conecta y revisa que la base responda
	if err != nil {
		return nil, err
	}
	if _, err := db.Migrate(context.Background(), migrations, "migrations");  err != nil { // deja la base en ultima version
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

// cierra la base
func (s *Store) Close() error { return s.db.Close() }

// revisa que la base responda
func (s *Store) Ping() error { return s.db.Ping() }

// igual que Ping pero con plazo, lo usa /readyz
func (s *Store) PingContext(ctx context.Context) error { return s.db.PingContext(ctx) }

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
		WHERE n.emailed_at IS NULL AND n.read_at IS NULL AND r.email_on AND r.email != ''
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
	if _, err := s.db.Exec(`DELETE FROM recipients WHERE email_on AND NOT EXISTS (SELECT 1 FROM notifications n WHERE n.user_id = recipients.user_id)`); err != nil { // no guarda correos de quien ya no tiene avisos
		return 0, err
	}
	return res.RowsAffected()
}

// fecha para una columna TIMESTAMPTZ, en UTC y con la precision de PostgreSQL
func fmtTime(t time.Time) time.Time { return t.UTC().Truncate(time.Microsecond) }

// convierte el texto que entrega database/sql al leer un TIMESTAMPTZ en fecha
func parseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s) // si el texto esta mal queda en cero
	return t.UTC()
}
// corre fn en una sola replica a la vez; si otra ya la esta corriendo no hace nada
func (s *Store) Exclusive(ctx context.Context, name string, fn func()) {
	if _, err := s.db.Exclusive(ctx, name, fn); err != nil {
		slog.Error("candado de tarea", "tarea", name, "error", err)
	}
}
