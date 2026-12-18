package mail

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// tiempos del envio de avisos por correo
const (
	digestEvery = time.Minute // revisa cada minuto
	digestDelay = 2 * time.Minute // espera 2 minutos por si el usuario lo lee en la plataforma
	digestMaxAge = 24 * time.Hour // no envia avisos de mas de un dia
	digestBatch = 100 // avisos por pasada
)

// aviso que falta enviar por correo
type Pending struct {
	ID int64 // numero del aviso
	UserID string // destinatario
	Name string // nombre
	Email string // correo
	Title string // texto
	Link string // enlace
}

// donde estan los avisos pendientes, lo cumple la base del core y la del servicio de avisos
type Queue interface {
	PendingEmails(createdBefore, createdAfter time.Time, limit int) ([]Pending, error) // avisos sin leer ni enviar agrupados por usuario
	MarkEmailed(ids []int64) error // marca avisos como enviados
	Exclusive(ctx context.Context, name string, fn func()) // corre fn en una sola replica a la vez
}

// envio periodico de los avisos por correo, un correo por usuario
type Digest struct {
	queue Queue // avisos pendientes
	cfg Config // servidor SMTP
	publicURL string // direccion publica para los enlaces
}

// crea el envio de avisos
func NewDigest(queue Queue, cfg Config, publicURL string) *Digest {
	return &Digest{queue: queue, cfg: cfg, publicURL: publicURL}
}

// envia los pendientes cada minuto hasta que se cancele el contexto
func (d *Digest) Run(ctx context.Context) {
	if !d.cfg.Enabled() { // sin correo configurado no hace nada
		slog.Info("avisos por correo desactivados: falta SMTP_HOST o SMTP_FROM")
		return
	}
	ticker := time.NewTicker(digestEvery) // reloj de cada minuto
	defer ticker.Stop()
	for {
		d.queue.Exclusive(ctx, "correo", func() { d.sendPending(time.Now()) }) // una sola replica envia, asi nadie recibe el correo dos veces
		select {
		case <-ctx.Done(): // el servidor se apaga
			return
		case <-ticker.C: // paso un minuto
		}
	}
}

// envia un correo por usuario con todos sus avisos pendientes
func (d *Digest) sendPending(now time.Time) {
	pending, err := d.queue.PendingEmails(now.Add(-digestDelay), now.Add(-digestMaxAge), digestBatch) // avisos que ya esperaron 2 minutos y no tienen mas de un dia
	if err != nil {
		slog.Error("avisos por correo pendientes", "error", err)
		return
	}
	for len(pending) > 0 { // mientras queden avisos
		n := 1 // avisos del mismo usuario
		for n < len(pending) && pending[n].UserID == pending[0].UserID { // cuenta los avisos seguidos del mismo usuario
			n++
		}
		batch := pending[:n] // avisos de este usuario
		pending = pending[n:] // el resto
		err := d.cfg.Send(d.message(batch)) // un solo correo con todos
		if err != nil && !Permanent(err) { // error temporal, se reintenta en la siguiente pasada
			slog.Error("enviar aviso por correo", "user_id", batch[0].UserID, "error", err)
			return
		}
		if err != nil { // rechazo definitivo, se marca como enviado para no insistir
			slog.Warn("aviso por correo rechazado", "user_id", batch[0].UserID, "error", err)
		}
		ids := make([]int64, len(batch)) // ids a marcar
		for i, p := range batch {
			ids[i] = p.ID
		}
		if err := d.queue.MarkEmailed(ids); err != nil { // marca como enviados
			slog.Error("marcar avisos enviados", "error", err)
			return
		}
	}
}

// arma el correo con la lista de avisos y sus enlaces
func (d *Digest) message(batch []Pending) Message {
	var b strings.Builder
	fmt.Fprintf(&b, "Hola, %s:\n\n", batch[0].Name) // saludo
	for _, p := range batch { // un aviso por linea con su enlace
		fmt.Fprintf(&b, "- %s\n  %s%s\n", p.Title, d.publicURL, p.Link)
	}
	fmt.Fprintf(&b, "\nRecibes este correo porque tienes activados los avisos de EduTrace. Puedes desactivarlos en «Mi cuenta»: %s/cuenta\n", d.publicURL)
	subject := batch[0].Title // con un aviso el asunto es ese aviso
	if len(batch) > 1 { // con varios el asunto dice cuantos
		subject = fmt.Sprintf("EduTrace: %d avisos nuevos", len(batch))
	}
	return Message{To: batch[0].Email, Subject: subject, Body: b.String()}
}