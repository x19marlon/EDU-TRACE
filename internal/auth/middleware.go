package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"
)

// CookieName es la cookie HttpOnly que guarda el token de sesión.
const CookieName = "edutrace_session"

// clave privada para guardar el usuario en el contexto de la peticion
type ctxKey struct{}

// UserFrom devuelve el usuario autenticado de la petición (nil si no hay).
func UserFrom(ctx context.Context) *User {
	u, _ := ctx.Value(ctxKey{}).(*User) // lee el usuario del contexto, nil si no hay
	return u
}

// responde un error en JSON
func writeErr(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status) // codigo HTTP
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg}) // cuerpo {"error": "..."}
}

// RequireAuth rechaza con 401 las peticiones sin una sesión válida.
func RequireAuth(store *Store, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(CookieName) // lee la cookie de sesion
		if err != nil { // no hay cookie
			writeErr(w, http.StatusUnauthorized, "no has iniciado sesión")
			return
		}
		u, ok := store.UserForSession(c.Value) // busca la sesion en la base
		if !ok { // sesion vencida o invalida
			writeErr(w, http.StatusUnauthorized, "la sesión expiró, vuelve a iniciar sesión")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, u))) // continua con el usuario guardado en el contexto
	})
}

// RequireRole exige sesión válida y el rol indicado (403 si no coincide).
func RequireRole(store *Store, role Role, next http.Handler) http.Handler {
	return RequireAuth(store, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { // primero exige sesion
		if UserFrom(r.Context()).Role != role { // el rol no coincide
			writeErr(w, http.StatusForbidden, "no tienes permiso para esta sección")
			return
		}
		next.ServeHTTP(w, r)
	}))
}

// exige sesion de estudiante o monitor
func RequireLearner(store *Store, next http.Handler) http.Handler {
	return RequireAuth(store, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { // primero exige sesion
		if !UserFrom(r.Context()).IsLearner() { // los profesores no pueden entrar
			writeErr(w, http.StatusForbidden, "no tienes permiso para esta sección")
			return
		}
		next.ServeHTTP(w, r)
	}))
}

// SingleFlight permite una sola operación en curso por usuario (p. ej. una
// compilación o una retroalimentación a la vez), para que nadie acapare CPU/GPU.
type SingleFlight struct {
	mu sync.Mutex // protege el mapa entre peticiones simultaneas
	active map[string]bool // usuarios con una peticion en curso
}

// crea el limitador vacio
func NewSingleFlight() *SingleFlight {
	return &SingleFlight{active: map[string]bool{}}
}

// Wrap devuelve 429 si el usuario ya tiene una petición en curso.
func (sf *SingleFlight) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := UserFrom(r.Context()).ID // usuario de la peticion
		sf.mu.Lock() // bloquea el mapa
		if sf.active[id] { // ya tiene una peticion en curso
			sf.mu.Unlock()
			writeErr(w, http.StatusTooManyRequests, "ya tienes una petición en curso, espera a que termine")
			return
		}
		sf.active[id] = true // marca la peticion en curso
		sf.mu.Unlock() // libera el mapa

		defer func() { // al terminar la peticion se desmarca
			sf.mu.Lock()
			delete(sf.active, id) // quita la marca
			sf.mu.Unlock()
		}()
		next.ServeHTTP(w, r) // atiende la peticion
	})
}

// LoginLimiter bloquea temporalmente una IP tras demasiados intentos fallidos.
type LoginLimiter struct {
	mu sync.Mutex // protege el mapa de fallos
	failures map[string][]time.Time // horas de los intentos fallidos por clave
	max int // intentos permitidos en la ventana
	window time.Duration // ventana de tiempo
}

// crea el limitador con su maximo y su ventana
func NewLoginLimiter(max int, window time.Duration) *LoginLimiter {
	return &LoginLimiter{failures: map[string][]time.Time{}, max: max, window: window}
}

// devuelve los fallos de la clave dentro de la ventana y borra los viejos, se llama con el mutex tomado
func (l *LoginLimiter) recentLocked(key string) []time.Time {
	cutoff := time.Now().Add(-l.window) // fallos anteriores a esta hora ya no cuentan
	kept := l.failures[key][:0] // reutiliza el mismo arreglo
	for _, t := range l.failures[key] {
		if t.After(cutoff) { // fallo reciente
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 { // no queda ninguno, se borra la clave
		delete(l.failures, key)
		return nil
	}
	l.failures[key] = kept // guarda solo los recientes
	return kept
}

// Blocked indica si la clave (IP) superó el máximo de fallos en la ventana.
func (l *LoginLimiter) Blocked(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.recentLocked(key)) >= l.max // alcanzo el maximo
}

// maximo de intentos
func (l *LoginLimiter) Max() int { return l.max }

// consume un intento, si no quedan devuelve cuanto falta para el siguiente
func (l *LoginLimiter) Take(key string) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	recent := l.recentLocked(key) // intentos recientes
	if len(recent) >= l.max { // no quedan intentos
		return time.Until(recent[0].Add(l.window)), false // espera hasta que venza el mas antiguo
	}
	l.failures[key] = append(recent, time.Now()) // registra el intento
	return 0, true
}

// Fail registra un intento fallido.
func (l *LoginLimiter) Fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.failures[key] = append(l.recentLocked(key), time.Now()) // agrega el fallo a los recientes
}
