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
	"github.com/marlon/edu-trace/internal/advices"
	"github.com/marlon/edu-trace/internal/config"
	"github.com/marlon/edu-trace/internal/mail"
)

// el compilador avisa si la base del servicio deja de servir para el envio de correos
var _ mail.Queue = (*advices.Store)(nil)

// servicio de avisos: guarda la campana y manda los correos, sin acceso a la base del core
func main() {
	cfg := config.Load() // usa AVISOS_*, SMTP_* y PUBLIC_URL
	dir := os.Getenv("AVISOS_DATA_DIR") // carpeta propia, nunca la del core
	if dir == "" {
		dir = "data-avisos"
	}
	store, err := advices.OpenStore(dir)
	if err != nil {
		slog.Error("no se pudo abrir la base de avisos", "error", err)
		os.Exit(1)
	}
	defer store.Close()

	if len(os.Args) == 3 && os.Args[1] == "importar" { // migracion de una sola vez: go run ./cmd/advices importar data/edutrace.db
		n, err := store.Import(context.Background(), os.Args[2])
		if err != nil {
			slog.Error("importar avisos del core", "error", err)
			os.Exit(1)
		}
		slog.Info("avisos importados", "avisos", n)
		return
	}
	if cfg.AvisosToken == "" { // sin clave cualquiera en la maquina podria leer los avisos
		slog.Error("AVISOS_TOKEN vacío: el servicio no arranca sin clave")
		os.Exit(1)
	}

	ctx, stop := context.WithCancel(context.Background()) // detiene los trabajos al apagar
	defer stop()
	mailCfg := mail.Config{Host: cfg.SMTPHost, Port: cfg.SMTPPort, User: cfg.SMTPUser, Password: cfg.SMTPPassword, From: cfg.SMTPFrom} // datos del servidor de correo
	go mail.NewDigest(store, mailCfg, cfg.PublicURL).Run(ctx) // envio periodico de avisos por correo
	go purgeLoop(ctx, store) // borra avisos de mas de 3 meses

	srv := &http.Server{
		Addr: net.JoinHostPort(cfg.AvisosHost, cfg.AvisosPort), // solo la red local
		Handler: advices.NewHandler(store, cfg.AvisosToken, mailCfg.Enabled()), // rutas con la clave
		ReadTimeout: 15 * time.Second, // tiempo maximo para leer la peticion
		WriteTimeout: 15 * time.Second, // ninguna respuesta es larga
		IdleTimeout: 60 * time.Second, // conexiones sin uso
	}
	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM) // ctrl+c y systemd
		<-sig
		stop() // detiene el correo y el borrado
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second) // deja terminar las peticiones en curso
		defer cancel()
		srv.Shutdown(sctx)
	}()
	slog.Info("EDU-TRACE avisos starting", "addr", srv.Addr, "data_dir", dir, "mail", mailCfg.Enabled())
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		slog.Error("server failed", "error", err)
		os.Exit(1)
	}
}

// borra cada 6 horas los avisos vencidos
func purgeLoop(ctx context.Context, store *advices.Store) {
	ticker := time.NewTicker(6 * time.Hour) // reloj que avisa cada 6 horas
	defer ticker.Stop()
	for {
		if n, err := store.Purge(time.Now()); err != nil {
			slog.Error("borrar avisos vencidos", "error", err)
		} else if n > 0 { // solo registra si se borro algo
			slog.Info("avisos vencidos borrados", "avisos", n)
		}
		select {
		case <-ctx.Done(): // el servicio se esta apagando
			return
		case <-ticker.C: // pasaron 6 horas
		}
	}
}
