package handler

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/marlon/edu-trace/internal/auth"
	"github.com/marlon/edu-trace/internal/mail"
)

// tiempos del envio de avisos por correo
const (
	mailEvery = time.Minute // revisa cada minuto
	mailDelay = 2 * time.Minute // espera 2 minutos por si el usuario lo lee en la plataforma
	mailMaxAge = 24 * time.Hour // no envia avisos de mas de un dia
	mailBatch = 100 // avisos por pasada
)

// maneja la campana de avisos
type NotificationsHandler struct {
	store *auth.Store // base de datos
	mailOn bool // el correo esta configurado
}

// crea el manejador
func NewNotificationsHandler(store *auth.Store, mailOn bool) *NotificationsHandler {
	return &NotificationsHandler{store: store, mailOn: mailOn}
}

// avisos mas si el correo esta disponible
type notificationsResponse struct {
	*auth.NotificationList // avisos
	EmailAvailable bool `json:"email_available"` // el servidor puede enviar correos
}

// GET de los avisos del usuario
func (h *NotificationsHandler) List(w http.ResponseWriter, r *http.Request) {
	list, err := h.store.Notifications(auth.UserFrom(r.Context()).ID) // ultimos avisos
	if err != nil {
		writeStoreErr(w, err, "cargar tus avisos")
		return
	}
	w.Header().Set("Cache-Control", "no-store") // siempre datos frescos
	writeJSON(w, http.StatusOK, notificationsResponse{NotificationList: list, EmailAvailable: h.mailOn})
}

// POST para marcar avisos como leidos
func (h *NotificationsHandler) Read(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs []int64 `json:"ids"` // avisos a marcar, vacio marca todos
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if len(req.IDs) > 100 { // limita la cantidad
		req.IDs = req.IDs[:100]
	}
	if err := h.store.MarkNotificationsRead(auth.UserFrom(r.Context()).ID, req.IDs); err != nil {
		writeStoreErr(w, err, "marcar los avisos como leídos")
		return
	}
	w.WriteHeader(http.StatusNoContent) // 204 sin cuerpo
}

// PUT para activar o desactivar los avisos por correo
func (h *NotificationsHandler) SetEmail(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled bool `json:"enabled"` // recibir correos
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := h.store.SetEmailNotifications(auth.UserFrom(r.Context()).ID, req.Enabled); err != nil {
		writeStoreErr(w, err, "guardar tu preferencia de correo")
		return
	}
	w.WriteHeader(http.StatusNoContent) // 204 sin cuerpo
}

// trabajo en segundo plano que envia los avisos pendientes por correo
type Mailer struct {
	store *auth.Store // base de datos
	cfg mail.Config // datos del servidor de correo
	publicURL string // direccion publica para los enlaces
}

// crea el enviador de correos
func NewMailer(store *auth.Store, cfg mail.Config, publicURL string) *Mailer {
	return &Mailer{store: store, cfg: cfg, publicURL: publicURL}
}

// envia los pendientes cada minuto hasta que se apague el servidor
func (m *Mailer) Run(ctx context.Context) {
	if !m.cfg.Enabled() { // sin correo configurado no hace nada
		slog.Info("avisos por correo desactivados: falta SMTP_HOST o SMTP_FROM")
		return
	}
	ticker := time.NewTicker(mailEvery) // reloj de cada minuto
	defer ticker.Stop()
	for {
		m.sendPending(time.Now()) // envia lo pendiente
		select {
		case <-ctx.Done(): // el servidor se apaga
			return
		case <-ticker.C: // paso un minuto
		}
	}
}

// envia un correo por usuario con todos sus avisos pendientes
func (m *Mailer) sendPending(now time.Time) {
	pending, err := m.store.PendingEmails(now.Add(-mailDelay), now.Add(-mailMaxAge), mailBatch) // avisos que ya esperaron 2 minutos y no tienen mas de un dia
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
		err := m.cfg.Send(m.message(batch)) // un solo correo con todos
		if err != nil && !mail.Permanent(err) { // error temporal, se reintenta en la siguiente pasada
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
		if err := m.store.MarkEmailed(ids); err != nil { // marca como enviados
			slog.Error("marcar avisos enviados", "error", err)
			return
		}
	}
}

// arma el correo con la lista de avisos y sus enlaces
func (m *Mailer) message(batch []auth.PendingEmail) mail.Message {
	var b strings.Builder
	fmt.Fprintf(&b, "Hola, %s:\n\n", batch[0].Name) // saludo
	for _, p := range batch { // un aviso por linea con su enlace
		fmt.Fprintf(&b, "- %s\n  %s%s\n", p.Title, m.publicURL, p.Link)
	}
	fmt.Fprintf(&b, "\nRecibes este correo porque tienes activados los avisos de EduTrace. Puedes desactivarlos en «Mi cuenta»: %s/cuenta\n", m.publicURL)
	subject := batch[0].Title // con un aviso el asunto es ese aviso
	if len(batch) > 1 { // con varios el asunto dice cuantos
		subject = fmt.Sprintf("EduTrace: %d avisos nuevos", len(batch))
	}
	return mail.Message{To: batch[0].Email, Subject: subject, Body: b.String()}
}
