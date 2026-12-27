package handler

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/marlon/edu-trace/internal/auth"
	"github.com/marlon/edu-trace/internal/config"
	"github.com/marlon/edu-trace/internal/model"
)

// AuthHandler agrupa registro, login, logout y sesión actual.
type AuthHandler struct {
	store *auth.Store // base de datos
	cfg *config.Config // configuracion, para el codigo docente y la cookie
	limiter *auth.LoginLimiter // limite de intentos fallidos por IP
	notices Notices // avisos para exportar datos
}

// crea el manejador con un limite de 10 fallos cada 15 minutos
func NewAuthHandler(store *auth.Store, cfg *config.Config, notices Notices) *AuthHandler {
	return &AuthHandler{
		store: store,
		cfg: cfg,
		limiter: store.NewLimiter("login", 10, 15*time.Minute), // compartido entre replicas
		notices: notices,
	}
}

// datos del usuario que se envian al navegador, sin hashes
type publicUser struct {
	ID string `json:"id"` // id
	Name string `json:"name"` // nombre
	Email string `json:"email"` // email
	Role auth.Role `json:"role"` // rol
	Activity auth.Activity `json:"activity"` // estadisticas
	HasRecovery bool `json:"has_recovery"` // ya tiene codigo de recuperacion
	ConsentAt *time.Time `json:"consent_at,omitempty"` // acepto la politica vigente
	ConsentOutdated bool `json:"consent_outdated,omitempty"` // acepto una version vieja
}

// convierte el usuario en su version publica
func toPublic(u *auth.User) publicUser {
	p := publicUser{ID: u.ID, Name: u.Name, Email: u.Email, Role: u.Role, Activity: u.Activity, HasRecovery: u.RecoveryHash != ""}
	if u.ConsentCurrent() { // acepto la version vigente
		p.ConsentAt = u.ConsentAt
	} else if u.ConsentAt != nil { // acepto una anterior, se le pide de nuevo
		p.ConsentOutdated = true
	}
	return p
}

// cuerpo del registro
type registerRequest struct {
	Name string `json:"name"` // nombre
	Email string `json:"email"` // email
	Password string `json:"password"` // contraseña
	Role auth.Role `json:"role"` // rol pedido
	TeacherCode string `json:"teacher_code"` // codigo docente si es profesor
	Consent bool `json:"consent"` // acepto la politica de datos
}

// cuerpo del inicio de sesion
type loginRequest struct {
	Email string `json:"email"` // email
	Password string `json:"password"` // contraseña
	Role auth.Role `json:"role"` // rol con el que intenta entrar
}

// IP del cliente sin el puerto
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr) // separa IP y puerto
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// decodeJSON lee un cuerpo JSON pequeño (formularios). Para cuerpos grandes usa decodeJSONLimit.
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	return decodeJSONLimit(w, r, v, 16*1024) // limite de 16 KB
}

// lee un JSON con un limite de tamaño, si falla responde 400
func decodeJSONLimit(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit) // corta cuerpos mas grandes que el limite
	if err := json.NewDecoder(r.Body).Decode(v); err != nil { // JSON invalido o demasiado grande
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: "cuerpo de la petición inválido"})
		return false
	}
	return true
}

// nombre del rol en español
func roleLabel(r auth.Role) string {
	switch r {
	case auth.RoleTeacher:
		return "profesor"
	case auth.RoleMonitor:
		return "monitor"
	}
	return "estudiante"
}

// Register maneja POST /api/auth/register.
func (h *AuthHandler) Register(w http.ResponseWriter, r *http.Request) {
	var req registerRequest
	if !decodeJSON(w, r, &req) {
		return
	}

	name := strings.TrimSpace(req.Name) // quita espacios
	if n := utf8.RuneCountInString(name); n < 2 || n > 80 { // largo del nombre
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: "el nombre debe tener entre 2 y 80 caracteres"})
		return
	}
	if addr, err := mail.ParseAddress(req.Email); err != nil || addr.Address != strings.TrimSpace(req.Email) || len(req.Email) > 254 { // email valido y sin nombre adjunto
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: "email inválido"})
		return
	}
	if n := utf8.RuneCountInString(req.Password); n < 8 || n > 128 { // largo de la contraseña
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: "la contraseña debe tener entre 8 y 128 caracteres"})
		return
	}
	if !req.Consent { // sin consentimiento no se crea la cuenta
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: "debes autorizar el tratamiento de tus datos personales para crear la cuenta"})
		return
	}

	switch req.Role {
	case auth.RoleStudent, auth.RoleMonitor: // roles libres
	case auth.RoleTeacher:
		// Las cuentas docentes requieren el código que define el servidor (TEACHER_CODE).
		ip := clientIP(r) // IP para el limite
		if h.limiter.Blocked(ip) { // demasiados intentos
			writeJSON(w, http.StatusTooManyRequests, model.ErrorResponse{Error: "demasiados intentos, espera unos minutos"})
			return
		}
		if h.cfg.TeacherCode == "" ||
			subtle.ConstantTimeCompare([]byte(req.TeacherCode), []byte(h.cfg.TeacherCode)) != 1 { // comparacion en tiempo constante
			h.limiter.Fail(ip) // cuenta el fallo
			writeJSON(w, http.StatusForbidden, model.ErrorResponse{Error: "código de profesor incorrecto"})
			return
		}
	default: // rol desconocido
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: "rol inválido"})
		return
	}

	u, err := h.store.CreateUser(name, req.Email, req.Password, req.Role) // crea la cuenta
	if errors.Is(err, auth.ErrEmailTaken) { // email repetido
		writeJSON(w, http.StatusConflict, model.ErrorResponse{Error: err.Error()})
		return
	}
	if err != nil {
		slog.Error("register failed", "error", err)
		writeJSON(w, http.StatusInternalServerError, model.ErrorResponse{Error: "no se pudo crear la cuenta"})
		return
	}

	consentAt, err := h.store.RecordConsent(u.ID) // guarda el consentimiento
	if err != nil {
		slog.Error("record consent failed", "user_id", u.ID, "error", err)
	} else { // actualiza la copia en memoria
		u.ConsentAt, u.ConsentVersion = &consentAt, auth.PrivacyVersion
	}
	slog.Info("user registered", "user_id", u.ID, "role", u.Role)
	code, err := h.store.NewRecoveryCode(u.ID) // codigo de recuperacion inicial
	if err != nil {
		slog.Error("recovery code failed", "user_id", u.ID, "error", err)
		code = "" // sin codigo si fallo
	}
	h.startSession(w, u, code) // inicia sesion y entrega el codigo
}

// Login maneja POST /api/auth/login.
func (h *AuthHandler) Login(w http.ResponseWriter, r *http.Request) {
	var req loginRequest
	if !decodeJSON(w, r, &req) {
		return
	}

	ip := clientIP(r) // IP para el limite
	if h.limiter.Blocked(ip) { // demasiados intentos
		writeJSON(w, http.StatusTooManyRequests, model.ErrorResponse{Error: "demasiados intentos, espera unos minutos"})
		return
	}

	u, err := h.store.Authenticate(req.Email, req.Password) // revisa email y contraseña
	if err != nil { // credenciales incorrectas
		h.limiter.Fail(ip) // cuenta el fallo
		writeJSON(w, http.StatusUnauthorized, model.ErrorResponse{Error: err.Error()})
		return
	}
	if req.Role != "" && req.Role != u.Role { // entro por la pestaña de otro rol
		writeJSON(w, http.StatusForbidden, model.ErrorResponse{
			Error: "esta cuenta es de " + roleLabel(u.Role) + ", no de " + roleLabel(req.Role),
		})
		return
	}

	h.startSession(w, u, "") // inicia sesion
}

// respuesta al iniciar sesion
type sessionResponse struct {
	publicUser // datos del usuario
	RecoveryCode string `json:"recovery_code,omitempty"` // codigo nuevo si se genero
}

// crea la sesion, pone la cookie y responde el usuario
func (h *AuthHandler) startSession(w http.ResponseWriter, u *auth.User, recoveryCode string) {
	token, expires, err := h.store.CreateSession(u.ID) // token nuevo
	if err != nil {
		slog.Error("create session failed", "error", err)
		writeJSON(w, http.StatusInternalServerError, model.ErrorResponse{Error: "no se pudo iniciar sesión"})
		return
	}
	http.SetCookie(w, &http.Cookie{ // cookie de sesion
		Name: auth.CookieName,
		Value: token, // token opaco
		Path: "/", // vale para todo el sitio
		Expires: expires, // vence con la sesion
		HttpOnly: true, // JavaScript no puede leerla
		Secure: h.cfg.CookieSecure, // solo por https en produccion
		SameSite: http.SameSiteLaxMode, // no se envia desde otros sitios en peticiones POST
	})
	resp := sessionResponse{publicUser: toPublic(u), RecoveryCode: recoveryCode}
	if recoveryCode != "" { // acaba de recibir codigo
		resp.HasRecovery = true
	}
	writeJSON(w, http.StatusOK, resp)
}

// Logout maneja POST /api/auth/logout.
func (h *AuthHandler) Logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(auth.CookieName); err == nil { // si hay cookie se borra la sesion
		if err := h.store.DeleteSession(c.Value); err != nil {
			slog.Error("delete session failed", "error", err)
		}
	}
	http.SetCookie(w, &http.Cookie{ // cookie vencida para borrarla del navegador
		Name: auth.CookieName,
		Value: "",
		Path: "/",
		MaxAge: -1, // la borra ya
		HttpOnly: true,
		Secure: h.cfg.CookieSecure,
		SameSite: http.SameSiteLaxMode,
	})
	w.WriteHeader(http.StatusNoContent) // 204 sin cuerpo
}

// Me maneja GET /api/auth/me (requiere sesión).
func (h *AuthHandler) Me(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, toPublic(auth.UserFrom(r.Context())))
}
