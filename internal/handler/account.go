package handler

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/marlon/edu-trace/internal/auth"
	"github.com/marlon/edu-trace/internal/model"
)

// valida el largo de una contraseña nueva, si falla ya respondio el error
func validNewPassword(w http.ResponseWriter, password string) bool {
	if n := utf8.RuneCountInString(password); n < 8 || n > 128 { // entre 8 y 128 caracteres
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: "la nueva contraseña debe tener entre 8 y 128 caracteres"})
		return false
	}
	return true
}

// POST para cambiar la contraseña conociendo la actual
func (h *AuthHandler) ChangePassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Current string `json:"current_password"` // contraseña actual
		New string `json:"new_password"` // contraseña nueva
	}
	if !decodeJSON(w, r, &req) || !validNewPassword(w, req.New) {
		return
	}
	if req.New == req.Current { // debe ser distinta
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: "la nueva contraseña debe ser distinta de la actual"})
		return
	}
	ip := clientIP(r) // IP para el limite de intentos
	if h.limiter.Blocked(ip) { // demasiados intentos fallidos
		writeJSON(w, http.StatusTooManyRequests, model.ErrorResponse{Error: "demasiados intentos, espera unos minutos"})
		return
	}
	user := auth.UserFrom(r.Context())
	err := h.store.ChangePassword(user.ID, req.Current, req.New) // cambia la contraseña
	if errors.Is(err, auth.ErrInvalidCredentials) { // la actual no coincide
		h.limiter.Fail(ip) // cuenta el fallo
		writeJSON(w, http.StatusForbidden, model.ErrorResponse{Error: "la contraseña actual no es correcta"})
		return
	}
	if err != nil {
		writeStoreErr(w, err, "cambiar la contraseña")
		return
	}
	if c, err := r.Cookie(auth.CookieName); err == nil { // cierra las demas sesiones y deja la actual
		if err := h.store.DeleteOtherSessions(user.ID, c.Value); err != nil {
			slog.Error("delete other sessions failed", "user_id", user.ID, "error", err)
		}
	}
	slog.Info("password changed", "user_id", user.ID)
	w.WriteHeader(http.StatusNoContent) // 204 sin cuerpo
}

// POST para generar un codigo de recuperacion nuevo, pide la contraseña
func (h *AuthHandler) RecoveryCode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Password string `json:"password"` // contraseña para confirmar
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	ip := clientIP(r) // IP para el limite
	if h.limiter.Blocked(ip) { // demasiados intentos
		writeJSON(w, http.StatusTooManyRequests, model.ErrorResponse{Error: "demasiados intentos, espera unos minutos"})
		return
	}
	user := auth.UserFrom(r.Context())
	if _, err := h.store.Authenticate(user.Email, req.Password); err != nil { // confirma la contraseña
		h.limiter.Fail(ip) // cuenta el fallo
		writeJSON(w, http.StatusForbidden, model.ErrorResponse{Error: "la contraseña no es correcta"})
		return
	}
	code, err := h.store.NewRecoveryCode(user.ID) // codigo nuevo
	if err != nil {
		writeStoreErr(w, err, "generar el código de recuperación")
		return
	}
	slog.Info("recovery code generated", "user_id", user.ID)
	writeJSON(w, http.StatusOK, map[string]string{"recovery_code": code}) // el usuario lo ve una sola vez
}

// POST sin sesion para recuperar la cuenta con el codigo
func (h *AuthHandler) Recover(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email string `json:"email"` // email de la cuenta
		Code string `json:"recovery_code"` // codigo de recuperacion
		New string `json:"new_password"` // contraseña nueva
	}
	if !decodeJSON(w, r, &req) || !validNewPassword(w, req.New) {
		return
	}
	ip := clientIP(r) // IP para el limite
	if h.limiter.Blocked(ip) { // demasiados intentos
		writeJSON(w, http.StatusTooManyRequests, model.ErrorResponse{Error: "demasiados intentos, espera unos minutos"})
		return
	}
	u, code, err := h.store.RecoverAccount(req.Email, req.Code, req.New) // cambia la contraseña y genera un codigo nuevo
	if errors.Is(err, auth.ErrInvalidRecovery) { // email o codigo incorrectos
		h.limiter.Fail(ip) // cuenta el fallo
		writeJSON(w, http.StatusUnauthorized, model.ErrorResponse{Error: err.Error()})
		return
	}
	if err != nil {
		slog.Error("account recovery failed", "error", err)
		writeJSON(w, http.StatusInternalServerError, model.ErrorResponse{Error: "no se pudo recuperar la cuenta"})
		return
	}
	slog.Info("account recovered", "user_id", u.ID)
	h.startSession(w, u, code) // inicia sesion y entrega el codigo nuevo
}

// POST para aceptar la politica de datos
func (h *AuthHandler) Consent(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFrom(r.Context())
	at, err := h.store.RecordConsent(user.ID) // guarda la aceptacion
	if err != nil {
		writeStoreErr(w, err, "registrar tu autorización")
		return
	}
	user.ConsentAt, user.ConsentVersion = &at, auth.PrivacyVersion // actualiza la copia en memoria
	slog.Info("privacy consent recorded", "user_id", user.ID, "version", auth.PrivacyVersion)
	writeJSON(w, http.StatusOK, toPublic(user)) // devuelve el usuario actualizado
}

// PATCH para cambiar el nombre
func (h *AuthHandler) UpdateProfile(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"` // nombre nuevo
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	name := strings.TrimSpace(req.Name) // quita espacios
	if n := utf8.RuneCountInString(name); n < 2 || n > 80 { // entre 2 y 80 caracteres
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: "el nombre debe tener entre 2 y 80 caracteres"})
		return
	}
	user := auth.UserFrom(r.Context())
	if err := h.store.UpdateName(user.ID, name); err != nil {
		writeStoreErr(w, err, "actualizar tu nombre")
		return
	}
	user.Name = name // actualiza la copia en memoria
	writeJSON(w, http.StatusOK, toPublic(user))
}

// GET para descargar todos los datos personales en JSON
func (h *AuthHandler) Export(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFrom(r.Context())
	data, err := h.store.ExportData(user) // arma la exportacion
	if err != nil {
		writeStoreErr(w, err, "exportar tus datos")
		return
	}
	if data.Notifications, err = h.notices.Export(r.Context(),user.ID); err != nil { // los avisos pueden estar en el servicio de avisos
		writeStoreErr(w,err, "exportar tus avisos")
		return
	}
	slog.Info("personal data exported", "user_id", user.ID)
	w.Header().Set("Content-Disposition", `attachment; filename="edutrace-mis-datos.json"`) // el navegador lo descarga
	w.Header().Set("Cache-Control", "no-store") // no se guarda en cache
	writeJSON(w, http.StatusOK, data)
}

// POST para borrar la cuenta, pide la contraseña
func (h *AuthHandler) DeleteAccount(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Password string `json:"password"` // contraseña para confirmar
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	ip := clientIP(r) // IP para el limite
	if h.limiter.Blocked(ip) { // demasiados intentos
		writeJSON(w, http.StatusTooManyRequests, model.ErrorResponse{Error: "demasiados intentos, espera unos minutos"})
		return
	}
	user := auth.UserFrom(r.Context())
	err := h.store.DeleteAccount(user.ID, req.Password) // borra la cuenta
	switch {
	case errors.Is(err, auth.ErrInvalidCredentials): // contraseña incorrecta
		h.limiter.Fail(ip)
		writeJSON(w, http.StatusForbidden, model.ErrorResponse{Error: "la contraseña no es correcta"})
		return
	case errors.Is(err, auth.ErrOwnsCourses): // profesor con materias
		writeJSON(w, http.StatusConflict, model.ErrorResponse{Error: err.Error()})
		return
	case err != nil:
		writeStoreErr(w, err, "eliminar tu cuenta")
		return
	}
	slog.Info("account deleted", "user_id", user.ID, "role", user.Role)
	h.Logout(w, r) // borra la cookie
}
