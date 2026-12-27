package auth

import (
	"context"
	"log/slog"
	"net/http"
	"time"
	"github.com/marlon/edu-trace/internal/pgdb"
)

// tiempo maximo que una operacion queda marcada como en curso si el proceso se cae sin soltarla
const inflightTTL = 5 * time.Minute

// LoginLimiter cuenta intentos por clave (IP o usuario) en una ventana de tiempo.
// los intentos viven en la tabla rate_hits, asi el limite cuenta entre todas las replicas
type LoginLimiter struct {
	db *pgdb.DB // base compartida
	name string // prefijo de las claves, separa los limites entre si
	max int // intentos permitidos en la ventana
	window time.Duration // ventana de tiempo
}

// crea un limite con nombre propio, su maximo y su ventana
func (s *Store) NewLimiter(name string, max int, window time.Duration) *LoginLimiter {
	return &LoginLimiter{db: s.db, name: name, max: max, window: window}
}

// maximo de intentos
func (l *LoginLimiter) Max() int { return l.max }

// Blocked indica si la clave supero el maximo de intentos en la ventana.
// si la base falla deja pasar, porque sin base tampoco hay login
func (l *LoginLimiter) Blocked(key string) bool {
	var n int
	err := l.db.QueryRow(`SELECT count(*) FROM rate_hits WHERE key = ? AND at > ?`, l.name+":"+key, fmtTime(time.Now().Add(-l.window))).Scan(&n)
	if err != nil {
		slog.Error("leer limite", "limite", l.name, "error", err)
		return false
	}
	return n >= l.max // alcanzo el maximo
}

// Fail registra un intento fallido.
func (l *LoginLimiter) Fail(key string) {
	now := time.Now()
	k := l.name + ":" + key
	if _, err := l.db.Exec(`INSERT INTO rate_hits (key, at) VALUES (?, ?)`, k, fmtTime(now)); err != nil {
		slog.Error("guardar intento", "limite", l.name, "error", err)
	}
	l.db.Exec(`DELETE FROM rate_hits WHERE key = ? AND at <= ?`, k, fmtTime(now.Add(-l.window))) // limpia los vencidos de esta clave
}

// consume un intento, si no quedan devuelve cuanto falta para el siguiente.
// el candado de la transaccion evita que dos replicas tomen el ultimo intento a la vez
func (l *LoginLimiter) Take(key string) (time.Duration, bool) {
	now := time.Now()
	k := l.name + ":" + key
	tx, err := l.db.Begin()
	if err != nil {
		slog.Error("leer limite", "limite", l.name, "error", err)
		return 0, true // sin base deja pasar
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock(1, hashtext(?))`, k); err != nil { // un solo pedido de esta clave a la vez
		return 0, true
	}
	cutoff := fmtTime(now.Add(-l.window)) // intentos anteriores ya no cuentan
	tx.Exec(`DELETE FROM rate_hits WHERE key = ? AND at <= ?`, k, cutoff) // limpia los vencidos
	var n int
	var oldest *time.Time
	if err := tx.QueryRow(`SELECT count(*), min(at) FROM rate_hits WHERE key = ? AND at > ?`, k, cutoff).Scan(&n, &oldest); err != nil {
		return 0, true
	}
	if n >= l.max { // no quedan intentos
		return oldest.Add(l.window).Sub(now), false // espera hasta que venza el mas antiguo
	}
	if _, err := tx.Exec(`INSERT INTO rate_hits (key, at) VALUES (?, ?)`, k, fmtTime(now)); err != nil {
		return 0, true
	}
	tx.Commit()
	return 0, true
}

// SingleFlight permite una sola operacion en curso por usuario (una compilacion o
// una retroalimentacion a la vez) en todas las replicas, para que nadie acapare CPU/GPU
type SingleFlight struct {
	db *pgdb.DB // base compartida
	name string // prefijo de las claves
}

// crea el limitador con nombre propio
func (s *Store) NewSingleFlight(name string) *SingleFlight {
	return &SingleFlight{db: s.db, name: name}
}

// marca la clave como en curso, falla si ya lo esta. una marca vencida se puede tomar
func (sf *SingleFlight) acquire(key, token string) (bool, error) {
	now := time.Now()
	res, err := sf.db.Exec(`INSERT INTO inflight (key, token, until) VALUES (?, ?, ?)
		ON CONFLICT (key) DO UPDATE SET token = EXCLUDED.token, until = EXCLUDED.until WHERE inflight.until < ?`,
		key, token, fmtTime(now.Add(inflightTTL)), fmtTime(now))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected() // 1 si la tomo, 0 si otro la tiene
	return n == 1, err
}

// Wrap devuelve 429 si el usuario ya tiene una peticion en curso.
func (sf *SingleFlight) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := sf.name + ":" + UserFrom(r.Context()).ID // clave del usuario
		token, err := randomHex(8) // identifica esta peticion para soltar solo su propia marca
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "error interno")
			return
		}
		ok, err := sf.acquire(key, token)
		if err != nil { // sin base no se puede atender
			slog.Error("marcar operacion en curso", "error", err)
			writeErr(w, http.StatusServiceUnavailable, "servicio no disponible, intenta de nuevo")
			return
		}
		if !ok { // ya tiene una peticion en curso
			writeErr(w, http.StatusTooManyRequests, "ya tienes una petición en curso, espera a que termine")
			return
		}
		defer sf.db.ExecContext(context.Background(), `DELETE FROM inflight WHERE key = ? AND token = ?`, key, token) // suelta la marca aunque la peticion se cancele
		next.ServeHTTP(w, r) // atiende la peticion
	})
}
