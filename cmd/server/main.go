package main

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/marlon/edu-trace/internal/advices"
	"github.com/marlon/edu-trace/internal/ai"
	"github.com/marlon/edu-trace/internal/ai_service"
	"github.com/marlon/edu-trace/internal/auth"
	"github.com/marlon/edu-trace/internal/compiler"
	"github.com/marlon/edu-trace/internal/config"
	"github.com/marlon/edu-trace/internal/handler"
	"github.com/marlon/edu-trace/internal/mail"
	"github.com/marlon/edu-trace/internal/outbox"
	"github.com/marlon/edu-trace/internal/probe"
	"github.com/marlon/edu-trace/internal/sandbox"
)

// el compilador avisa si las implementaciones reales dejan de cumplir las interfaces que usa handler
var _ handler.Runner = (*compiler.Compiler)(nil) // asegurando que compiler.Compiler implementa la interfaz Runner
var _ handler.Runner = (*sandbox.Client)(nil) // asegurando que el cliente del servicio sandbox implementa la interfaz Runner
var _ handler.Assistant = (*ai.OllamaClient)(nil) // asegurando que ai.OllamaClient implementa la interfaz Assistant
var _ handler.Assistant = (*aiservice.Client)(nil) // asegurando que el cliente del servicio de IA implementa la interfaz Assistant
var _ handler.Notices = (*handler.LocalNotices)(nil) // asegurando que los avisos locales implementan la interfaz Notices
var _ handler.Notices = (*advices.Client)(nil) // asegurando que el cliente del servicio de avisos implementa la interfaz Notices

// plazo para terminar las peticiones en curso al apagar; Kubernetes espera 30 s antes de matar el proceso
const shutdownGrace = 25 * time.Second

// punto de entrada del backend, arma todas las piezas y levanta el servidor HTTP
func main() {
	cfg := config.Load() // lee la configuracion desde las variables de entorno
	if _, err := handler.ParseTrustedProxies(cfg.TrustedProxies); cfg.TrustProxy && err != nil { // una red mal escrita no arranca
		slog.Error("configuracion invalida", "error", err)
		os.Exit(1)
	}

	// compilador local o servicio sandbox aparte
	var runner handler.Runner // quien compila y corre el codigo de los estudiantes
	if cfg.SandboxURL != "" { // el codigo de los estudiantes corre en otro proceso
		client := sandbox.NewClient(cfg.SandboxURL, cfg.SandboxToken) // cliente HTTP del servicio sandbox
		if err := client.Ping(context.Background()); err != nil { // solo avisa, el core arranca igual y /api/health queda degradado
			slog.Warn("el servicio sandbox no responde, compilar dará error hasta que vuelva", "url", cfg.SandboxURL, "error", err)
		}
		runner = client
	} else {
		if err := compiler.CheckSandbox(cfg.Sandbox); err != nil { // revisa que bubblewrap este disponible
			slog.Error("sandbox no disponible por ello lamentablemente el servidor no ejecutará código sin aislamiento", "error", err)
			os.Exit(1) // sin aislamiento no se arranca
		}
		if cfg.Sandbox == "none" { // modo desarrollo sin aislamiento
			slog.Warn("SANDBOX=none: el código de los estudiantes se ejecuta sin aislamiento, úsalo solo en desarrollo")
		} else if !compiler.TmpLimited() { // version vieja de bubblewrap que no limita /tmp
			slog.Warn("esta versión de bubblewrap no limita el tamaño de /tmp en el sandbox; actualízala a 0.8 o superior")
		}
		runner = compiler.New(cfg) // compila dentro del mismo proceso con su limite de sandboxes simultaneos
	}
	if !cfg.CookieSecure && strings.HasPrefix(cfg.PublicURL, "https://") { // aviso si hay https pero la cookie no es segura
		slog.Warn("PUBLIC_URL usa HTTPS pero COOKIE_SECURE no es true: la cookie de sesión podría viajar sin cifrar")
	}

	// apertura de la base de datos
	store, err := auth.OpenStore(cfg.DatabaseURL, cfg.DataDir, cfg.SessionTTL) // conecta a PostgreSQL y aplica el esquema
	if err != nil {
		slog.Error("no se pudo abrir el almacén de usuarios", "error", err)
		os.Exit(1) // sin base de datos no hay servidor
	}
	if cfg.TeacherCode == "" { // sin codigo docente nadie puede registrarse como profesor
		slog.Warn("TEACHER_CODE vacío, el registro de cuentas docentes está deshabilitado")
	}
	store.SetRetention(time.Duration(cfg.RetentionDays) * 24 * time.Hour) // dias que se guardan los datos de periodos cerrados

	// IA local con Ollama o servicio de IA aparte, si no hay ninguno assistant queda en nil y la plataforma sigue sin IA
	var assistant handler.Assistant // queda en nil si no hay IA
	if cfg.IAURL != "" { // la IA corre en otro proceso, el core solo le manda datos anonimizados
		client := aiservice.NewClient(cfg.IAURL, cfg.IAToken) // cliente HTTP del servicio de IA
		if err := client.Ping(context.Background()); err != nil { // solo avisa, las rutas de IA responden error hasta que vuelva
			slog.Warn("el servicio de IA no responde, la retroalimentación no funciona temporalmente", "url", cfg.IAURL, "error", err)
		}
		assistant = client
	} else if ollamaClient, err := ai.NewOllamaClient(cfg); err != nil {
		slog.Warn("Ollama no disponible, la retroalimentacion esta deshabilitada", "error", err) // la plataforma sigue funcionando sin IA
	} else {
		assistant = ollamaClient // cliente listo para usar
	}

	// trabajos en segundo plano
	drafts := handler.NewDraftQueue(store, assistant, time.Duration(cfg.OllamaTimeout)*time.Second)                                    // cola de propuestas automaticas de la IA
	workerCtx, stopWorker := context.WithCancel(context.Background()) // contexto para detener los trabajos al apagar
	var workers sync.WaitGroup // espera a que los trabajos terminen antes de cerrar la base
	defer stopWorker()                                                                                                                 // detiene los trabajos al salir de main
	workers.Go(func() { drafts.Run(workerCtx) }) // arranca la cola en su propia goroutine
	mailCfg := mail.Config{Host: cfg.SMTPHost, Port: cfg.SMTPPort, User: cfg.SMTPUser, Password: cfg.SMTPPassword, From: cfg.SMTPFrom} // datos del servidor de correo
	// avisos en la base del core o en el servicio de avisos
	var notices handler.Notices // campana de avisos
	var sink outbox.Sink // destino de los eventos del outbox
	if cfg.AvisosURL != "" { // los avisos y el correo viven en otro proceso
		client := advices.NewClient(cfg.AvisosURL, cfg.AvisosToken) // cliente HTTP del servicio de avisos
		if err := client.Ping(context.Background()); err != nil { // solo avisa, el outbox guarda los eventos hasta que vuelva
			slog.Warn("el servicio de avisos no responde; los avisos esperan en el outbox hasta que vuelva", "url", cfg.AvisosURL, "error", err)
		}
		notices, sink = client, advicesSink{client: client, store: store}
	} else {
		notices, sink = handler.NewLocalNotices(store, mailCfg.Enabled()), store // la campana sigue en la base del core
		workers.Go(func() { mail.NewDigest(store, mailCfg, cfg.PublicURL).Run(workerCtx) }) // envio periodico de avisos por correo
	}
	workers.Go(func() { outbox.New(store, sink).Run(workerCtx) }) // entrega los eventos del outbox a la campana de avisos
	workers.Go(func() { purgeLoop(workerCtx, store) }) // borrado periodico de datos vencidos y limites viejos
	if cfg.RetentionDays == 0 { // sin plazo solo limpia los limites
		slog.Warn("RETENTION_DAYS=0: los datos de los periodos cerrados no se borran automáticamente")
	}

	router := handler.NewRouter(cfg, runner, assistant, store, drafts, notices) // registra todas las rutas y middlewares
	probes := probe.New(store.PingContext) // listo solo si la base responde

	// configuracion del servidor HTTP
	srv := &http.Server{
		Addr: net.JoinHostPort(cfg.Host, cfg.Port), // direccion donde escucha
		Handler: probes.Wrap(router), // sondas /livez y /readyz delante de todas las rutas
		ReadTimeout: 15 * time.Second, // tiempo maximo para leer la peticion
		WriteTimeout: 200 * time.Second, // Long for Ollama responses
		IdleTimeout: 60 * time.Second, // tiempo que se mantiene viva una conexion sin uso
	}

	// registro de arranque con la configuracion principal
	slog.Info("EDU-TRACE server iniciando",
		"addr", srv.Addr,
		"sandbox", cfg.Sandbox,
		"sandbox_url", cfg.SandboxURL, // vacio si compila dentro del mismo proceso
		"g++", cfg.GppPath,
		"ollama_url", cfg.OllamaBaseURL,
		"ollama_model", cfg.OllamaModel,
		"ollama_enabled", assistant != nil,
		"ia_url", cfg.IAURL, // vacio si usa Ollama directo
		"avisos_url", cfg.AvisosURL, // vacio si los avisos estan en la base del core
	)

	sigCtx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM) // ctrl+c, systemd y Kubernetes
	defer stopSignals()
	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed { // atiende peticiones hasta el apagado
			slog.Error("server failed", "error", err)
			os.Exit(1)
		}
	}()
	<-sigCtx.Done() // espera la señal de apagado
	slog.Info("apagando")
	probes.Drain() // /readyz da 503 y el balanceador deja de mandar trafico
	stopWorker() // detiene la cola, el outbox, el correo y el borrado
	ctx, cancel := context.WithTimeout(context.Background(), shutdownGrace) // plazo para las peticiones en curso
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil { // deja terminar las peticiones en curso sin aceptar nuevas
		slog.Error("shutdown error", "error", err)
	}
	workers.Wait() // un trabajo a medias de la IA vuelve a pendiente antes de cerrar la base
	if err := store.Close(); err != nil { // cierra la base de datos al terminar
		slog.Error("close store", "error", err)
	}
	slog.Info("apagado completo")
}

// borra cada 6 horas los datos que ya superaron el plazo de conservacion y los limites vencidos
func purgeLoop(ctx context.Context, store *auth.Store) {
	ticker := time.NewTicker(6 * time.Hour) // reloj que avisa cada 6 horas
	defer ticker.Stop()                     // detiene el reloj al salir
	for {
		store.Exclusive(ctx, "purga", func() { // una sola replica borra a la vez
			report, err := store.Purge(time.Now()) // borra materias, cuentas, avisos y sesiones vencidas
			if err != nil {
				slog.Error("borrado de datos vencidos", "error", err)
			} else if !report.Empty() { // solo registra si se borro algo
				slog.Info("datos vencidos borrados", "materias", report.Courses, "cuentas", report.Accounts,
					"avisos", report.Notifications, "registros_ia", report.AIRequests, "sesiones", report.Sessions, "outbox", report.Outbox)
			}
		})
		select {
		case <-ctx.Done(): // el servidor se esta apagando
			return
		case <-ticker.C: // pasaron 6 horas, se repite el borrado
		}
	}
}

// adapta el cliente del servicio de avisos al destino del outbox
type advicesSink struct {
	client *advices.Client // cliente del servicio
	store *auth.Store // para marcar el evento como entregado
}

// manda el evento al servicio y lo marca como entregado, si se cae entre los dos pasos se reenvia y el servicio no lo duplica
func (a advicesSink) Deliver(ctx context.Context, it auth.OutboxItem) error {
	if err := a.client.Send(ctx, it.ID, it.Topic, it.Payload); err != nil { // queda en el outbox y se reintenta
		return err
	}
	return a.store.MarkOutboxSent(it.ID)
}
