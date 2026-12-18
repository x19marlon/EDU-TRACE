// Package pgtest crea una base PostgreSQL vacia para cada prueba y la borra al terminar
package pgtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"testing"
	"github.com/jackc/pgx/v5"
)

// servidor de pruebas por defecto, el mismo del docker compose de desarrollo
const defaultURL = "postgres://postgres:edutrace@127.0.0.1:5432/postgres?sslmode=disable"

// crea una base nueva y devuelve su direccion, la base se borra cuando termina la prueba
func NewDB(t testing.TB) string {
	t.Helper()
	admin := os.Getenv("EDUTRACE_TEST_DATABASE_URL") // permite usar otro servidor
	if admin == "" {
		admin = defaultURL
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, admin) 
	if err != nil {
		t.Fatalf("sin PostgreSQL para las pruebas (levantalo con docker compose up -d postgres o define EDUTRACE_TEST_DATABASE_URL): %v", err)
	}
	defer conn.Close(ctx)
	b := make([]byte, 6) // nombre aleatorio para que las pruebas en paralelo no choquen
	rand.Read(b)
	name := "prueba_" + hex.EncodeToString(b)
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatalf("crear base de prueba: %v", err)
	}
	t.Cleanup(func() { // borra la base al terminar, aunque queden conexiones abiertas
		c, err := pgx.Connect(context.Background(), admin)
		if err != nil {
			return
		}
		defer c.Close(context.Background())
		c.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
	})
	u, err := url.Parse(admin) // misma direccion, otra base
	if err != nil {
		t.Fatalf("direccion de pruebas invalida: %v", err)
	}
	u.Path = "/" + name
	return u.String()
}