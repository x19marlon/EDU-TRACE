package main

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	"github.com/marlon/edu-trace/internal/ai"
	"github.com/marlon/edu-trace/internal/config"
	"github.com/marlon/edu-trace/internal/probe"
	"github.com/marlon/edu-trace/internal/ai_service"
)

// el compilador avisa si el cliente de Ollama deja de cumplir lo que atiende el servicio
var _ aiservice.Backend = (*ai.OllamaClient)(nil)

// servicio de IA, recibe datos anonimizados del core y responde con Ollama, sin base de datos
func main() {
	cfg := config.Load() // usa OLLAMA_* e IA_*
	if cfg.IAToken == "" { // clave requerida 
		slog.Error("IA_TOKEN vacío: el servicio no arranca sin clave")
		os.Exit(1)
	}
	client, err := ai.NewOllamaClient(cfg) // carga el syllabus y prepara el cliente
	if err != nil {
		slog.Error("no se pudo preparar el cliente de Ollama posiblemente al no haber syllabus comprobable", "error", err)
		os.Exit(1)
	}
	pctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	if err := client.Ping(pctx); err != nil { // solo avisa, Ollama puede arrancar despues
		slog.Warn("Ollama no responde todavía, pero el endpoint de salud responde 503 hasta que vuelva", "error", err)
	}
	cancel()

	probes := probe.New(func(context.Context) error { return nil }) // listo aunque Ollama no responda: /health con clave lo informa al core
	srv := &http.Server{
		Addr: net.JoinHostPort(cfg.IAHost, cfg.IAPort), // solo la red local
		Handler: probes.Wrap(aiservice.NewHandler(client, cfg.IAToken)), // sondas sin clave, el resto con la clave
		ReadTimeout: 15 * time.Second, // tiempo maximo para leer la peticion
		WriteTimeout: time.Duration(cfg.OllamaTimeout)*time.Second + time.Minute, // la respuesta mas larga de Ollama mas un margen
		IdleTimeout: 60 * time.Second, // conexiones sin uso
	}
	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM) // ctrl+c y systemd
		<-sig
		probes.Drain() // /readyz da 503 mientras termina
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second) // deja terminar las respuestas en curso
		defer cancel()
		srv.Shutdown(ctx)
	}()
	slog.Info("EDU-TRACE ia iniciando", "addr", srv.Addr, "ollama_url", cfg.OllamaBaseURL, "model", cfg.OllamaModel, "prompt", client.PromptVersion())
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		slog.Error("server failed", "error", err)
		os.Exit(1)
	}
}