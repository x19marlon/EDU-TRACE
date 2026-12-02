package handler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/marlon/edu-trace/internal/ai"
	"github.com/marlon/edu-trace/internal/auth"
)

// tiempos de la cola de propuestas
const (
	draftRetryAfter = 2 * time.Minute // espera antes de reintentar una que fallo
	draftIdleCheck = 30 * time.Second // revisa la cola cada 30 segundos aunque nadie la despierte
	pingCacheFor = 30 * time.Second // cuanto se recuerda si Ollama respondio
)

// trabajo en segundo plano que genera las propuestas de la IA para cada entrega oficial
type DraftQueue struct {
	store *auth.Store // base de datos
	reviews *ReviewsHandler // genera y guarda las propuestas
	timeout time.Duration // tiempo maximo por propuesta
	wake chan struct{} // señal para despertar la cola cuando llega una entrega
	mu sync.Mutex // protege los campos de estado
	lastErr string // ultimo error
	lastErrAt time.Time // cuando fue
	lastOKAt time.Time // ultima propuesta exitosa
	pingAt time.Time // ultima vez que se probo Ollama
	pingOK bool // resultado de esa prueba
}

// crea la cola, el canal tiene espacio para una señal
func NewDraftQueue(store *auth.Store, ollama *ai.OllamaClient, timeout time.Duration) *DraftQueue {
	return &DraftQueue{store: store, reviews: NewReviewsHandler(store, ollama), timeout: timeout, wake: make(chan struct{}, 1)}
}

// despierta la cola sin bloquear si ya tenia una señal pendiente
func (q *DraftQueue) Wake() {
	select {
	case q.wake <- struct{}{}: // deja la señal
	default: // ya habia una, no hace falta otra
	}
}

// procesa trabajos uno por uno hasta que se apague el servidor
func (q *DraftQueue) Run(ctx context.Context) {
	if q.reviews.ollama == nil { // sin IA no hay cola
		slog.Warn("cola de propuestas detenida: Ollama no está disponible")
		return
	}
	if err := q.store.ResetRunningJobs(); err != nil { // recupera lo que quedo a medias
		slog.Error("reiniciar la cola de propuestas", "error", err)
	}
	ticker := time.NewTicker(draftIdleCheck) // reloj de revision
	defer ticker.Stop()
	for {
		for ctx.Err() == nil && q.process(ctx) { // procesa mientras haya trabajos
		}
		select {
		case <-ctx.Done(): // apagado
			return
		case <-q.wake: // llego una entrega
		case <-ticker.C: // paso el tiempo de revision
		}
	}
}

// procesa un trabajo, devuelve false si no habia nada que hacer
func (q *DraftQueue) process(ctx context.Context) bool {
	job, err := q.store.ClaimJob(draftRetryAfter) // toma el siguiente trabajo
	if err != nil {
		slog.Error("tomar trabajo de la cola", "error", err)
		return false
	}
	if job == nil { // cola vacia
		return false
	}
	needed, err := q.store.NeedsAIDraft(job.SubmissionID) // revisa si aun hace falta la propuesta
	if err != nil {
		q.store.FinishJob(job.SubmissionID, auth.JobFailed, auth.JobError(err), false)
		return true
	}
	if !needed { // el profesor ya la reviso o la descarto
		q.store.FinishJob(job.SubmissionID, auth.JobSkipped, "", true)
		return true
	}
	jobCtx, cancel := context.WithTimeout(ctx, q.timeout) // limite de tiempo para la IA
	defer cancel()
	start := time.Now() // inicio del cronometro
	_, err = q.reviews.generate(jobCtx, job.TeacherID, job.SubmissionID, true) // genera y guarda la propuesta
	q.store.RecordAIRequest(auth.AIRequest{Kind: auth.AIKindAutoDraft, GroupID: q.store.SubmissionGroup(job.SubmissionID),
		Role: auth.SystemActorRole, TotalMs: time.Since(start).Milliseconds(), OK: err == nil, Error: errText(err),
		Model: q.reviews.ollama.Model(), PromptVersion: q.reviews.ollama.PromptVersion()})
	if ctx.Err() != nil { // se apago el servidor, vuelve a pendiente
		q.store.FinishJob(job.SubmissionID, auth.JobPending, "", false)
		return false
	}
	if errors.Is(err, auth.ErrAlreadyReturned) { // el profesor la devolvio mientras tanto
		q.store.FinishJob(job.SubmissionID, auth.JobSkipped, "", true)
		return true
	}
	if err != nil { // fallo la IA
		final := errors.Is(err, ai.ErrPromptTooLong) || errors.Is(err, auth.ErrNotFound) || errors.Is(err, errNotOfficial) // errores que no se arreglan reintentando
		slog.Error("propuesta automática fallida", "submission_id", job.SubmissionID, "intento", job.Attempts, "error", err)
		q.store.FinishJob(job.SubmissionID, auth.JobFailed, auth.JobError(err), final)
		q.mu.Lock()
		q.lastErr, q.lastErrAt = auth.JobError(err), time.Now()
		q.mu.Unlock()
		return true
	}
	q.store.FinishJob(job.SubmissionID, auth.JobDone, "", false) // propuesta lista
	q.mu.Lock()
	q.lastOKAt = time.Now()
	q.mu.Unlock()
	return true
}

// estado de la IA que ve el profesor
type aiStatus struct {
	Available bool `json:"available"` // Ollama responde
	LastError string `json:"last_error,omitempty"` // ultimo error
	LastErrorAt *time.Time `json:"last_error_at,omitempty"` // cuando fue
	LastOKAt *time.Time `json:"last_ok_at,omitempty"` // ultima propuesta exitosa
	*auth.QueueOverview // resumen de la cola
}

// indica si Ollama responde, guardando el resultado 30 segundos
func (q *DraftQueue) available(ctx context.Context) bool {
	if q.reviews.ollama == nil { // no hay IA
		return false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if time.Since(q.pingAt) < pingCacheFor { // usa el resultado reciente
		return q.pingOK
	}
	pctx, cancel := context.WithTimeout(ctx, 3*time.Second) // 3 segundos para responder
	defer cancel()
	q.pingOK, q.pingAt = q.reviews.ollama.Ping(pctx) == nil, time.Now() // prueba y guarda
	return q.pingOK
}

// GET del estado de la IA y de la cola para el profesor
func (q *DraftQueue) Status(w http.ResponseWriter, r *http.Request) {
	overview, err := q.store.TeacherQueue(auth.UserFrom(r.Context()).ID) // resumen de la cola
	if err != nil {
		writeStoreErr(w, err, "consultar la cola de la IA")
		return
	}
	st := aiStatus{Available: q.available(r.Context()), QueueOverview: overview} // estado
	q.mu.Lock()
	if q.lastErr != "" { // hubo un error
		at := q.lastErrAt
		st.LastError, st.LastErrorAt = q.lastErr, &at
	}
	if !q.lastOKAt.IsZero() { // hubo un exito
		at := q.lastOKAt
		st.LastOKAt = &at
	}
	q.mu.Unlock()
	writeJSON(w, http.StatusOK, st)
}
