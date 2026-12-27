package main

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
	"github.com/marlon/edu-trace/internal/advices"
	"github.com/marlon/edu-trace/internal/config"
	"github.com/marlon/edu-trace/internal/mail"
	"github.com/marlon/edu-trace/internal/probe"
)

// el compilador avisa si la base del servicio deja de servir para el envio de correos
var _ mail.Queue = (*advices.Store)(nil)

// servicio de avisos: guarda la campana y manda los correos, sin acceso a la base del core
func main() {
	cfg := config.Load() // usa AVISOS_*, SMTP_* y PUBLIC_URL
	store, err := advices.OpenStore(cfg.AvisosDatabaseURL) // base propia, nunca la del core
	if err != nil {
		slog.Error("no se pudo abrir la base de avisos", "error", err)
		os.Exit(1)
	}
	defer store.Close()

	if cfg.AvisosToken == "" { // sin clave cualquiera en la maquina podria leer los avisos
		slog.Error("AVISOS_TOKEN vacío: el servicio no arranca sin clave")
		os.Exit(1)
	}

	ctx, stop := context.WithCancel(context.Background()) // detiene los trabajos al apagar
	defer stop()
	mailCfg := mail.Config{Host: cfg.SMTPHost, Port: cfg.SMTPPort, User: cfg.SMTPUser, Password: cfg.SMTPPassword, From: cfg.SMTPFrom} // datos del servidor de correo
	var workers sync.WaitGroup // espera a que los trabajos terminen antes de cerrar la base
	workers.Go(func() { mail.NewDigest(store, mailCfg, cfg.PublicURL).Run(ctx) }) // envio periodico de avisos por correo
	workers.Go(func() { purgeLoop(ctx, store) }) // borra avisos de mas de 3 meses
	probes := probe.New(store.PingContext) // listo solo si la base responde

	srv := &http.Server{
		Addr: net.JoinHostPort(cfg.AvisosHost, cfg.AvisosPort), // solo la red local
		Handler: probes.Wrap(advices.NewHandler(store, cfg.AvisosToken, mailCfg.Enabled())), // sondas sin clave, el resto con la clave
		ReadTimeout: 15 * time.Second, // tiempo maximo para leer la peticion
		WriteTimeout: 15 * time.Second, // ninguna respuesta es larga
		IdleTimeout: 60 * time.Second, // conexiones sin uso
	}
	sigCtx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM) // ctrl+c, systemd y Kubernetes
	defer stopSignals()
	slog.Info("EDU-TRACE avisos starting", "addr", srv.Addr, "mail", mailCfg.Enabled())
	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("server failed", "error", err)
			os.Exit(1)
		}
	}()
	<-sigCtx.Done() // espera la señal de apagado
	probes.Drain() // deja de recibir trafico
	stop() // detiene el correo y el borrado
	sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second) // deja terminar las peticiones en curso
	defer cancel()
	srv.Shutdown(sctx)
	workers.Wait() // espera los trabajos antes de cerrar la base (defer store.Close)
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
