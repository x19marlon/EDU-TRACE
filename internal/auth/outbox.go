package auth

import (
	"context"
	"encoding/json"
	"time"
)

// evento pendiente de la tabla outbox
type OutboxItem struct {
	ID int64 // numero del evento
	Topic string // tipo de evento, por ahora solo "notice"
	Payload []byte // datos del evento en JSON
}

// aviso guardado en el outbox antes de llegar a la campana
type NoticeEvent struct {
	UserID string `json:"user_id"` // destinatario
	Kind string `json:"kind"` // tipo de aviso
	Title string `json:"title"` // texto
	Link string `json:"link,omitempty"` // pagina a la que lleva
	CreatedAt time.Time `json:"created_at"` // fecha de la accion que genero el aviso
}

// guarda el aviso en el outbox dentro de la misma transaccion de la accion
func notify(q querier, userID, kind, title, link string) error {
	if userID == "" { // sin destinatario no hay aviso
		return nil
	}
	ev := NoticeEvent{UserID: userID, Kind: kind, Title: truncateText(title, maxNoticeTitle), Link: link, CreatedAt: time.Now()} // evento con el texto recortado
	payload, err := json.Marshal(ev) // evento a JSON
	if err != nil {
		return err
	}
	_, err = q.Exec(`INSERT INTO outbox (topic, payload, created_at) VALUES ('notice', ?, ?)`, string(payload), fmtTime(ev.CreatedAt)) // queda pendiente hasta que el dispatcher lo entregue
	return err
}

// eventos que aun no se han entregado, del mas viejo al mas nuevo
func (s *Store) PendingOutbox(limit int) ([]OutboxItem, error) {
	rows, err := s.db.Query(`SELECT id, topic, payload FROM outbox WHERE sent_at IS NULL ORDER BY id LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OutboxItem
	for rows.Next() {
		var it OutboxItem
		if err := rows.Scan(&it.ID, &it.Topic, &it.Payload); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// marca un evento como entregado
func (s *Store) MarkOutboxSent(id int64) error {
	_, err := s.db.Exec(`UPDATE outbox SET sent_at = ? WHERE id = ?`, fmtTime(time.Now()), id)
	return err
}

// entrega un evento: crea el aviso en la campana y lo marca como enviado en la misma transaccion
func (s *Store) Deliver(ctx context.Context, it OutboxItem) error {
	var ev NoticeEvent
	if it.Topic != "notice" || json.Unmarshal(it.Payload, &ev) != nil { // evento desconocido o dañado, se marca para no trabar la cola
		return s.MarkOutboxSent(it.ID)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// solo crea el aviso si el usuario todavia existe
	if _, err := tx.Exec(`INSERT INTO notifications (user_id, kind, title, link, created_at)
		SELECT ?, ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM users WHERE id = ?)`,
		ev.UserID, ev.Kind, ev.Title, ev.Link, fmtTime(ev.CreatedAt), ev.UserID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE outbox SET sent_at = ? WHERE id = ?`, fmtTime(time.Now()), it.ID); err != nil { // marca el evento como entregado
		return err
	}
	return tx.Commit()
}
