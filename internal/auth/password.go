package auth

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
)

// Parámetros recomendados por OWASP para PBKDF2-HMAC-SHA256.
const (
	pbkdf2Iterations = 600_000 // vueltas del algoritmo, hacen lento adivinar contraseñas
	saltLen = 16 // bytes de sal aleatoria
	keyLen = 32 // bytes del hash resultante
)

var b64 = base64.RawStdEncoding // base64 sin relleno

// HashPassword devuelve "pbkdf2-sha256$<iter>$<salt>$<hash>".
func HashPassword(password string) (string, error) {
	salt := make([]byte, saltLen) // sal nueva para cada contraseña
	if _, err := rand.Read(salt); err != nil { // la llena con bytes aleatorios
		return "", err
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, pbkdf2Iterations, keyLen) // calcula el hash
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("pbkdf2-sha256$%d$%s$%s", pbkdf2Iterations, b64.EncodeToString(salt), b64.EncodeToString(key)), nil // guarda algoritmo, iteraciones, sal y hash juntos
}

// CheckPassword compara la contraseña con un hash generado por HashPassword en tiempo constante.
func CheckPassword(password, encoded string) bool {
	parts := strings.Split(encoded, "$") // separa las partes del hash guardado
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" { // formato desconocido
		return false
	}
	iter, err := strconv.Atoi(parts[1]) // iteraciones con que se creo
	if err != nil || iter <= 0 {
		return false
	}
	salt, err := b64.DecodeString(parts[2]) // sal original
	if err != nil {
		return false
	}
	want, err := b64.DecodeString(parts[3]) // hash guardado
	if err != nil {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, iter, len(want)) // hash de la contraseña recibida con la misma sal
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, want) == 1 // comparacion que tarda lo mismo aunque difieran al inicio
}

// dummyHash se usa para que un login con email inexistente tarde lo mismo que uno real.
var dummyHash, _ = HashPassword("edu-trace-timing-equalizer")
