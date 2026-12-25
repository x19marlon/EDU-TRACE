package handler

import (
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"time"
	"github.com/marlon/edu-trace/internal/auth"
	"github.com/marlon/edu-trace/internal/config"
)

// registra todas las rutas de la API con sus permisos y aplica los middlewares
func NewRouter(cfg *config.Config, comp Runner, ollama Assistant, store *auth.Store, drafts *DraftQueue, notices Notices) http.Handler {
	mux := http.NewServeMux() // enrutador de Go con metodo y parametros en la ruta
	authH := NewAuthHandler(store, cfg, notices) // manejador de cuentas
	compileFlight := store.NewSingleFlight("compilar") // una compilacion a la vez por usuario
	feedbackFlight := store.NewSingleFlight("ia") // un pedido a la IA a la vez por usuario
	var aiLimit *auth.LoginLimiter // limite de pedidos a la IA por hora
	if cfg.AIRequestsPerHour > 0 { // 0 significa sin limite
		aiLimit = store.NewLimiter("ia_hora", cfg.AIRequestsPerHour, time.Hour)
	}

	mux.Handle("GET /api/health", NewHealthHandler(store, drafts, cfg.DataDir, cfg.DiskMinFreePercent, comp,notices)) // estado del servidor para el monitoreo

	// Auth
	mux.HandleFunc("POST /api/auth/register", authH.Register) // crear cuenta
	mux.HandleFunc("POST /api/auth/login", authH.Login) // iniciar sesion
	mux.HandleFunc("POST /api/auth/logout", authH.Logout) // cerrar sesion
	mux.Handle("GET /api/auth/me", auth.RequireAuth(store, http.HandlerFunc(authH.Me))) // usuario de la sesion actual
	mux.HandleFunc("POST /api/auth/recover", authH.Recover) // recuperar la cuenta con el codigo
	mux.Handle("POST /api/auth/password", auth.RequireAuth(store, http.HandlerFunc(authH.ChangePassword))) // cambiar la contraseña
	mux.Handle("POST /api/auth/recovery-code", auth.RequireAuth(store, http.HandlerFunc(authH.RecoveryCode))) // generar un codigo de recuperacion nuevo
	mux.Handle("POST /api/auth/consent", auth.RequireAuth(store, http.HandlerFunc(authH.Consent))) // aceptar la politica de datos
	mux.Handle("PATCH /api/auth/profile", auth.RequireAuth(store, http.HandlerFunc(authH.UpdateProfile))) // cambiar el nombre
	mux.Handle("GET /api/auth/export", auth.RequireAuth(store, http.HandlerFunc(authH.Export))) // descargar los datos personales
	mux.Handle("POST /api/auth/delete", auth.RequireAuth(store, http.HandlerFunc(authH.DeleteAccount))) // borrar la cuenta

	noticesH := NewNotificationsHandler(notices) // manejador de avisos
	mux.Handle("GET /api/notifications", auth.RequireAuth(store, http.HandlerFunc(noticesH.List))) // avisos de la campana
	mux.Handle("POST /api/notifications/read", auth.RequireAuth(store, http.HandlerFunc(noticesH.Read))) // marcar avisos como leidos
	mux.Handle("PUT /api/notifications/email", auth.RequireAuth(store, http.HandlerFunc(noticesH.SetEmail))) // activar o desactivar avisos por correo
	// docente y sus clases
	classes := NewClassesHandler(store, comp, drafts) // manejador de materias, clases y entregas
	teacher := func(f http.HandlerFunc) http.Handler { return auth.RequireRole(store, auth.RoleTeacher, f) } // atajo para rutas solo de profesor
	student := func(h http.Handler) http.Handler { return auth.RequireLearner(store, h) } // atajo para rutas de estudiante o monitor
	mux.Handle("GET /api/teacher/courses", teacher(classes.Courses)) // materias del profesor
	mux.Handle("POST /api/teacher/courses", teacher(classes.CreateCourse)) // crear materia
	mux.Handle("POST /api/teacher/courses/{id}/groups", teacher(classes.CreateGroup)) // crear clase en una materia
	mux.Handle("GET /api/teacher/groups/{id}", teacher(classes.Group)) // detalle de una clase
	mux.Handle("GET /api/teacher/groups/{id}/submissions", teacher(classes.GroupSubmissions)) // entregas de una clase
	mux.Handle("GET /api/teacher/groups/{id}/performance", teacher(classes.Performance)) // grafico nota vs esfuerzo
	mux.Handle("GET /api/teacher/submissions/{id}", teacher(classes.Submission)) // entrega completa
	mux.Handle("POST /api/teacher/groups/{id}/assignments", teacher(classes.CreateAssignment)) // crear taller
	mux.Handle("GET /api/teacher/groups/{id}/assignments", teacher(classes.GroupAssignments)) // talleres de una clase
	mux.Handle("PATCH /api/teacher/courses/{id}", teacher(classes.RenameCourse)) // renombrar materia
	mux.Handle("DELETE /api/teacher/courses/{id}", teacher(classes.DeleteCourse)) // borrar materia
	mux.Handle("PATCH /api/teacher/groups/{id}", teacher(classes.RenameGroup)) // renombrar clase
	mux.Handle("DELETE /api/teacher/groups/{id}", teacher(classes.DeleteGroup)) // borrar clase
	mux.Handle("POST /api/teacher/groups/{id}/join-code", teacher(classes.RegenerateJoinCode)) // codigo de ingreso nuevo
	mux.Handle("DELETE /api/teacher/groups/{id}/students/{student}", teacher(classes.RemoveStudent)) // sacar a un estudiante
	mux.Handle("POST /api/teacher/groups/{id}/students/{student}/reset-code", teacher(classes.IssueResetCode)) // codigo para restablecer la contraseña de un estudiante
	mux.Handle("POST /api/teacher/courses/{id}/close", teacher(classes.CloseCourse)) // cerrar el periodo
	mux.Handle("POST /api/teacher/courses/{id}/clone", teacher(classes.CloneCourse)) // copiar la materia al siguiente periodo
	mux.Handle("POST /api/teacher/courses/{id}/teachers", teacher(classes.AddCoTeacher)) // compartir la materia con otro profesor
	mux.Handle("DELETE /api/teacher/courses/{id}/teachers/{teacher}", teacher(classes.RemoveCoTeacher)) // retirar a un coprofesor
	mux.Handle("GET /api/teacher/groups/{id}/alerts", teacher(classes.StudentAlerts)) // alertas tempranas
	mux.Handle("GET /api/teacher/groups/{id}/students/{student}/report", teacher(classes.StudentReport)) // reporte de un estudiante
	mux.Handle("GET /api/teacher/groups/{id}/similarity", teacher(classes.Similarity)) // codigo similar entre entregas
	mux.Handle("POST /api/teacher/courses/{id}/reopen", teacher(classes.ReopenCourse)) // reabrir el periodo
	mux.Handle("POST /api/teacher/groups/{id}/monitors", teacher(classes.AddMonitor)) // asignar monitor
	mux.Handle("DELETE /api/teacher/groups/{id}/monitors/{monitor}", teacher(classes.RemoveMonitor)) // quitar monitor
	mux.Handle("PUT /api/teacher/assignments/{id}", teacher(classes.UpdateAssignment)) // editar taller
	mux.Handle("DELETE /api/teacher/assignments/{id}", teacher(classes.DeleteAssignment)) // borrar taller
	mux.Handle("GET /api/teacher/courses/{id}/raes", teacher(classes.CourseRAEs)) // RAE de una materia
	mux.Handle("POST /api/teacher/courses/{id}/raes", teacher(classes.CreateRAE)) // crear RAE
	mux.Handle("PATCH /api/teacher/raes/{id}", teacher(classes.UpdateRAE)) // editar RAE
	mux.Handle("DELETE /api/teacher/raes/{id}", teacher(classes.DeleteRAE)) // borrar RAE
	mux.Handle("GET /api/teacher/groups/{id}/rae-matrix", teacher(classes.RAEMatrix)) // rendimiento por RAE
	mux.Handle("PATCH /api/teacher/groups/{id}/ai-mode", teacher(classes.SetAIMode)) // cambiar el modo de IA
	mux.Handle("GET /api/teacher/groups/{id}/examples", teacher(classes.GroupExamples)) // catalogo de ejemplos de sintaxis
	mux.Handle("PATCH /api/teacher/groups/{id}/examples", teacher(classes.SetGroupExamples)) // activar o quitar ejemplos
	mux.Handle("GET /api/teacher/groups/{id}/metrics", teacher(classes.Metrics)) // indicadores de la clase
	mux.Handle("GET /api/teacher/groups/{id}/audit", teacher(classes.GroupAudit)) // bitacora de la clase
	mux.Handle("POST /api/teacher/groups/{id}/ai-queue/retry", teacher(classes.RetryDrafts)) // reintentar propuestas fallidas
	mux.Handle("PUT /api/teacher/courses/{id}/thresholds", teacher(classes.SetThresholds)) // metas de tiempos
	mux.Handle("GET /api/teacher/ai-status", teacher(drafts.Status)) // estado de la IA y de la cola
	mux.Handle("GET /api/teacher/groups/{id}/errors", teacher(classes.FrequentErrors)) // errores frecuentes
	mux.Handle("GET /api/teacher/groups/{id}/review-plan", teacher(classes.ReviewPlan)) // tiempo estimado de revision
	mux.Handle("GET /api/teacher/groups/{id}/export/notas.csv", teacher(classes.ExportGrades)) // exportar notas
	mux.Handle("GET /api/teacher/groups/{id}/export/revisiones.csv", teacher(classes.ExportReviews)) // exportar revisiones
	mux.Handle("GET /api/teacher/questions", teacher(classes.OpenQuestions)) // preguntas sin responder
	mux.Handle("POST /api/teacher/questions/{id}/answer", teacher(classes.AnswerQuestion)) // responder pregunta
	mux.Handle("POST /api/teacher/submissions/{id}/tests", auth.RequireRole(store, auth.RoleTeacher, compileFlight.Wrap(http.HandlerFunc(classes.RerunTests)))) // volver a correr los casos, una a la vez por profesor
	reviews := NewReviewsHandler(store, ollama) // manejador del panel de revision
	mux.Handle("GET /api/teacher/submissions/{id}/review", teacher(reviews.Get)) // revision de una entrega
	mux.Handle("PUT /api/teacher/submissions/{id}/review", teacher(reviews.Save)) // guardar o devolver la revision
	mux.Handle("POST /api/teacher/submissions/{id}/review/discard", teacher(reviews.Discard)) // descartar la propuesta de la IA
	mux.Handle("POST /api/teacher/submissions/{id}/review/time", teacher(reviews.AddTime)) // sumar tiempo de revision
	mux.Handle("GET /api/teacher/submissions/{id}/audit", teacher(reviews.Audit)) // bitacora de una entrega

	annotations := NewAnnotationsHandler(store) // manejador de marcas
	mux.Handle("POST /api/teacher/submissions/{id}/annotations", teacher(annotations.Create)) // marcar el codigo
	mux.Handle("DELETE /api/teacher/annotations/{id}", teacher(annotations.Delete)) // borrar una marca

	monitors := NewMonitorHandler(store) // manejador del monitor
	monitor := func(f http.HandlerFunc) http.Handler { return auth.RequireRole(store, auth.RoleMonitor, f) } // atajo para rutas solo de monitor
	mux.Handle("DELETE /api/teacher/monitor-feedback/{id}", teacher(monitors.DeleteFeedback)) // borrar comentario de un monitor
	mux.Handle("GET /api/monitor/groups", monitor(monitors.Groups)) // clases del monitor
	mux.Handle("GET /api/monitor/groups/{id}", monitor(monitors.Group)) // detalle de una clase del monitor
	mux.Handle("GET /api/monitor/groups/{id}/submissions", monitor(monitors.Submissions)) // entregas de la clase
	mux.Handle("GET /api/monitor/groups/{id}/assignments", monitor(monitors.Assignments)) // talleres de la clase
	mux.Handle("GET /api/monitor/submissions/{id}", monitor(monitors.Submission)) // entrega completa
	mux.Handle("POST /api/monitor/submissions/{id}/feedback", monitor(monitors.AddFeedback)) // comentar una entrega
	mux.Handle("DELETE /api/monitor/feedback/{id}", monitor(monitors.DeleteFeedback)) // borrar su comentario
	mux.Handle("POST /api/monitor/submissions/{id}/annotations", monitor(annotations.Create)) // marcar el codigo
	mux.Handle("DELETE /api/monitor/annotations/{id}", monitor(annotations.Delete)) // borrar su marca
	mux.Handle("POST /api/monitor/submissions/{id}/annotations/send", monitor(annotations.Send)) // enviar sus marcas al estudiante
	mux.Handle("POST /api/monitor/questions/{id}/answer", monitor(classes.AnswerQuestion)) // responder pregunta

	//  adjuntos de talleres
	mux.Handle("GET /api/assignments/{id}/files/{file}", auth.RequireAuth(store, http.HandlerFunc(classes.AssignmentFile))) // descargar adjunto, el permiso se revisa adentro

	// Clases y envios del estudiante
	mux.Handle("GET /api/student/groups", student(http.HandlerFunc(classes.MyGroups))) // clases del estudiante
	mux.Handle("POST /api/student/groups/join", student(http.HandlerFunc(classes.Join))) // inscribirse con codigo
	mux.Handle("GET /api/student/submissions", student(http.HandlerFunc(classes.MySubmissions))) // ultimas entregas
	mux.Handle("GET /api/student/submissions/{id}", student(http.HandlerFunc(classes.MySubmission))) // una entrega propia
	mux.Handle("GET /api/student/history", student(http.HandlerFunc(classes.MyHistory))) // historial completo
	mux.Handle("GET /api/student/assignments", student(http.HandlerFunc(classes.MyAssignments))) // talleres de sus clases
	mux.Handle("GET /api/student/examples", student(http.HandlerFunc(classes.MyExamples))) // ejemplos de sintaxis de sus clases
	mux.Handle("POST /api/student/submissions", student(compileFlight.Wrap(http.HandlerFunc(classes.Submit)))) // entrega oficial, una a la vez
	mux.Handle("POST /api/student/submissions/{id}/questions", student(http.HandlerFunc(classes.AskQuestion))) // preguntar sobre una revision
	mux.Handle("POST /api/student/ratings", student(http.HandlerFunc(classes.RateFeedback))) // decir si entendio la retroalimentacion
	mux.Handle("GET /api/student/progress", student(http.HandlerFunc(classes.MyProgress))) // progreso
	mux.Handle("GET /api/practice", auth.RequireAuth(store, http.HandlerFunc(classes.PracticeList))) // banco de ejercicios

	// Endpoint de compilacion
	mux.Handle("POST /api/compile", auth.RequireAuth(store, compileFlight.Wrap(NewCompileHandler(comp, store)))) // compilar y ejecutar, una a la vez por usuario

	// Endpoint de feedback y chat pedagógico
	if ollama != nil { // con IA se registran los manejadores reales
		mux.Handle("POST /api/feedback", auth.RequireAuth(store, feedbackFlight.Wrap(NewFeedbackHandler(ollama, store, aiLimit)))) // retroalimentacion o pista de la IA
		mux.Handle("POST /api/chat", auth.RequireAuth(store, feedbackFlight.Wrap(NewChatHandler(ollama, store, aiLimit)))) // chat con el tutor
		analysisHandler := auth.RequireRole(store, auth.RoleTeacher, feedbackFlight.Wrap(NewAnalysisHandler(ollama, store))) // analisis solo para profesores
		mux.Handle("POST /api/teacher/groups/{id}/students/{student}/analysis", analysisHandler) // analisis del proceso de un estudiante
		mux.Handle("POST /api/teacher/submissions/{id}/review/draft", // pedir propuesta a la IA
			auth.RequireRole(store, auth.RoleTeacher, feedbackFlight.Wrap(http.HandlerFunc(reviews.Draft))))
		slog.Info("feedback endpoint enabled", "model", ollama.Model()) // con servicio de IA el modelo lo informa el servicio
	} else { // sin IA las mismas rutas responden que no esta disponible
		unavailable := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { // respuesta 503
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{
				"error": "Ollama no está configurado. La retroalimentación con IA no está disponible.",
			})
		})
		mux.Handle("POST /api/teacher/submissions/{id}/review/draft", auth.RequireRole(store, auth.RoleTeacher, unavailable)) // sin IA responde 503
		mux.Handle("POST /api/feedback", auth.RequireAuth(store, unavailable)) // sin IA responde 503
		mux.Handle("POST /api/chat", auth.RequireAuth(store, unavailable)) // sin IA responde 503
		mux.Handle("POST /api/teacher/groups/{id}/students/{student}/analysis", auth.RequireRole(store, auth.RoleTeacher, unavailable)) // sin IA responde 503
		slog.Warn("feedback endpoint disabled — Ollama client not available")
	}

	// Middleware
	var handler http.Handler = mux // se envuelve de adentro hacia afuera
	handler = compressMiddleware(handler) // comprime JSON y CSV
	handler = corsMiddleware(handler, cfg.AllowedOrigins) // permite solo el frontend
	handler = securityHeaders(handler, cfg.CookieSecure) // encabezados de seguridad
	handler = loggingMiddleware(handler) // registra cada peticion
	var trusted []netip.Prefix // redes del proxy, vacio si no hay proxy
	if cfg.TrustProxy {
		if nets, err := ParseTrustedProxies(cfg.TrustedProxies); err != nil { // main ya lo revisa al arrancar
			slog.Error("TRUSTED_PROXIES invalido, no se confia en ningun proxy", "error", err)
		} else {
			trusted = nets
		}
	}
	handler = proxyMiddleware(handler, trusted) // primero corrige la IP si hay proxy

	return handler
}

// solo acepta peticiones que cambian datos desde los origenes permitidos y responde los encabezados CORS
func corsMiddleware(next http.Handler, allowedOrigins string) http.Handler {
	allowed := map[string]bool{} // conjunto de origenes permitidos
	for _, o := range strings.Split(allowedOrigins, ",") { // separados por coma
		allowed[strings.TrimSpace(o)] = true
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin") // origen que envia el navegador

		if origin != "" && !allowed[origin] && r.Method != http.MethodGet && r.Method != http.MethodHead { // otro sitio intentando cambiar datos
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "origen no permitido"})
			return
		}

		if allowed[origin] { // origen permitido
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Credentials", "true") // permite enviar la cookie
			w.Header().Add("Vary", "Origin") // la respuesta depende del origen
		}
		w.Header().Set("Access-Control-Allow-Methods", "GET,POST,PUT,PATCH,DELETE,OPTIONS") // metodos permitidos
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type") // encabezados permitidos
		w.Header().Set("Access-Control-Expose-Headers", "Content-Disposition") // el frontend puede leer el nombre de las descargas
		w.Header().Set("Access-Control-Max-Age", "86400") // el navegador recuerda esto un dia

		if r.Method == http.MethodOptions { // consulta previa del navegador
			w.WriteHeader(http.StatusNoContent)
			return
		}

		next.ServeHTTP(w, r)
	})
}

// loggingMiddleware logs each request with slog.
func loggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now() // inicio del cronometro
		next.ServeHTTP(w, r) // atiende la peticion
		slog.Info("request",
			"method", r.Method,
			"path", r.URL.Path,
			"duration", time.Since(start).String(),
			"remote", r.RemoteAddr,
		)
	})
}
