package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	"github.com/marlon/edu-trace/internal/compiler"
	"github.com/marlon/edu-trace/internal/config"
	"github.com/marlon/edu-trace/internal/probe"
	"github.com/marlon/edu-trace/internal/sandbox"
)

// Servicio que compila y corre el codigo de los estudiantes sin la DB
func main() {
	cfg := config.Load() // lee la configuracion de entorno
	if cfg.SandboxToken == "" { // si no hay token secreto no arranca
		slog.Error("SANDBOX_TOKEN vacío: el servicio no arranca sin clave")
		os.Exit(1)
	}

	if err := compiler.CheckSandbox(cfg.Sandbox); err != nil { // sin aislamiento no se arranca
		slog.Error("sandbox no disponible", "error", err)
		os.Exit(1)
	}

	probes := probe.New(func(context.Context) error { return nil }) // sin base: listo mientras no se apague, bwrap ya se reviso al arrancar
	srv := &http.Server{
		Addr: net.JoinHostPort(cfg.SandboxHost, cfg.SandboxPort), // solo la red local
		Handler: probes.Wrap(newMux(compiler.New(cfg), cfg.SandboxToken)), // sondas sin clave, el resto con la clave
		ReadTimeout: 15 * time.Second, // tiempo maximo para leer la peticion
		WriteTimeout: 5 * time.Minute, // espera de cupo mas compilacion mas casos
	}
	go func() {
		sig := make(chan os.Signal, 1) // canal para recibir SIGINT y SIGTERM
		signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM) 
		<-sig
		probes.Drain() // /readyz da 503 mientras termina
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second) // deja terminar las compilaciones en curso
		defer cancel()
		srv.Shutdown(ctx)
	}()
	slog.Info("EDU-TRACE sandbox iniciando", "addr", srv.Addr, "sandbox", cfg.Sandbox, "g++", cfg.GppPath)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		slog.Error("servicio fallido", "error", err)
		os.Exit(1)
	}
}

// rutas del servicio separado de main para poder probarlo
func newMux(comp *compiler.Compiler, token string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+sandbox.RunPath, func(w http.ResponseWriter, r *http.Request) { // compilar y correr
		var req sandbox.RunRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, sandbox.MaxRequest)).Decode(&req); err != nil { // lectura con limite
			http.Error(w, "petición inválida", http.StatusBadRequest)
			return
		}
		res := comp.CompileAndTest(r.Context(), req.Code, req.Stdin, req.Tests)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(res)
	})
	mux.HandleFunc("GET "+sandbox.HealthPath, func(w http.ResponseWriter, r *http.Request) { // revisar el aislamiento
		if err := comp.Ping(r.Context()); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { // toda peticion debe traer la clave
		if subtle.ConstantTimeCompare([]byte(r.Header.Get(sandbox.TokenHeader)), []byte(token)) != 1 { // comparacion sin filtrar tiempos
			http.Error(w, "no autorizado", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	})
}