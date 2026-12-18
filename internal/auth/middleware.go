package auth

import (
	"context"
	"encoding/json"
	"net/http"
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
