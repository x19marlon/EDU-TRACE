package handler

import (
	"context"
	"net/http"
	"github.com/marlon/edu-trace/internal/auth"
	"github.com/marlon/edu-trace/internal/model"
)

// maneja la campana de avisos
type NotificationsHandler struct {
	notices Notices // base del core o servicio de avisos
}

// crea el manejador
func NewNotificationsHandler(notices Notices) *NotificationsHandler {
	return &NotificationsHandler{notices: notices}
}

// GET de los avisos del usuario
func (h *NotificationsHandler) List(w http.ResponseWriter, r *http.Request) {
	list, err := h.notices.List(r.Context(), auth.UserFrom(r.Context()).ID) // ultimos avisos
	if err != nil {
		writeStoreErr(w, err, "cargar tus avisos")
		return
	}
	w.Header().Set("Cache-Control", "no-store") // siempre datos frescos
	writeJSON(w, http.StatusOK, list)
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
	if err := h.notices.MarkRead(r.Context(), auth.UserFrom(r.Context()).ID, req.IDs); err != nil {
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
	if err := h.notices.SetEmail(r.Context(), auth.UserFrom(r.Context()).ID, req.Enabled); err != nil {
		writeStoreErr(w, err, "guardar tu preferencia de correo")
		return
	}
	w.WriteHeader(http.StatusNoContent) // 204 sin cuerpo
}

// avisos guardados en la base del core, se usa cuando no hay servicio de avisos
type LocalNotices struct {
	store *auth.Store // base de datos
	mailOn bool // el correo esta configurado
}

// crea los avisos locales
func NewLocalNotices(store *auth.Store, mailOn bool) *LocalNotices {
	return &LocalNotices{store: store, mailOn: mailOn}
}

// ultimos avisos del usuario
func (l *LocalNotices) List(_ context.Context, userID string) (*model.NotificationList, error) {
	list, err := l.store.Notifications(userID)
	if err != nil {
		return nil, err
	}
	list.EmailAvailable = l.mailOn // el servidor puede enviar correos
	return list, nil
}

// marca avisos como leidos
func (l *LocalNotices) MarkRead(_ context.Context, userID string, ids []int64) error {
	return l.store.MarkNotificationsRead(userID, ids)
}

// activa o desactiva los correos
func (l *LocalNotices) SetEmail(_ context.Context, userID string, on bool) error {
	return l.store.SetEmailNotifications(userID, on)
}

// todos los avisos del usuario
func (l *LocalNotices) Export(_ context.Context, userID string) ([]model.Notification, error) {
	return l.store.ExportNotifications(userID)
}

// revisa la base
func (l *LocalNotices) Ping(context.Context) error { return l.store.Ping() }