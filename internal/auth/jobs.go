package auth

import (
	"database/sql"
	"errors"
	"log/slog"
	"strings"
	"time"
)

// estados de un trabajo en la cola de la IA
const (
	JobPending = "pendiente" // esperando turno
	JobRunning = "procesando" // la IA lo esta generando
	JobDone = "lista" // propuesta creada
	JobFailed = "error" // fallo
	JobSkipped = "omitida" // ya no hacia falta
	MaxJobAttempts = 3 // intentos antes de rendirse
)

// trabajo tomado de la cola
type AIJob struct {
	SubmissionID string // entrega a revisar
	TeacherID string // profesor dueño de la materia
	Attempts int // intentos hechos
}

// agrega una entrega a la cola si no estaba
func enqueueJob(q querier, submissionID string, at time.Time) error {
	_, err := q.Exec(`INSERT INTO ai_jobs (submission_id, status, enqueued_at) VALUES (?, 'pendiente', ?)
		ON CONFLICT(submission_id) DO NOTHING`, submissionID, fmtTime(at)) // si ya estaba no se duplica
	return err
}

// al arrancar devuelve a pendiente lo que quedo procesando cuando se apago el servidor
func (s *Store) ResetRunningJobs() error {
	_, err := s.db.Exec(`UPDATE ai_jobs SET status = 'pendiente' WHERE status = 'procesando'`)
	return err
}

// toma el trabajo mas antiguo pendiente o fallido que ya pueda reintentarse
func (s *Store) ClaimJob(retryAfter time.Duration) (*AIJob, error) {
	tx, err := s.db.Begin() // toma y marca en una transaccion; SKIP LOCKED salta los que otro ya tomo
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	now := time.Now().UTC() // hora actual
	var j AIJob
	err = tx.QueryRow(`SELECT j.submission_id, c.teacher_id, j.attempts
		FROM ai_jobs j
		JOIN submissions s ON s.id = j.submission_id
		JOIN class_groups g ON g.id = s.group_id
		JOIN courses c ON c.id = g.course_id
		WHERE j.status = 'pendiente' OR (j.status = 'error' AND j.attempts < ? AND j.finished_at < ?)
		ORDER BY j.enqueued_at LIMIT 1 FOR UPDATE OF j SKIP LOCKED`, MaxJobAttempts, fmtTime(now.Add(-retryAfter))).Scan(&j.SubmissionID, &j.TeacherID, &j.Attempts) // el mas antiguo primero
	if errors.Is(err, sql.ErrNoRows) { // cola vacia
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`UPDATE ai_jobs SET status = 'procesando', attempts = attempts + 1, started_at = ?, error = ''
		WHERE submission_id = ?`, fmtTime(now), j.SubmissionID); err != nil { // lo marca como procesando y suma un intento
		return nil, err
	}
	j.Attempts++ // copia en memoria
	return &j, tx.Commit()
}

// cierra un trabajo con su estado, final impide nuevos reintentos
func (s *Store) FinishJob(submissionID, status, errMsg string, final bool) {
	attempts := "attempts" // deja los intentos como estan
	if final { // sube los intentos al maximo para que no se reintente
		attempts = "GREATEST(attempts, ?)"
	}
	args := []any{status, errMsg, fmtTime(time.Now())} // estado, error y fecha
	if final {
		args = append(args, MaxJobAttempts)
	}
	args = append(args, submissionID) // entrega
	if _, err := s.db.Exec(`UPDATE ai_jobs SET status = ?, error = ?, finished_at = ?, attempts = `+attempts+`
		WHERE submission_id = ?`, args...); err != nil {
		slog.Error("cerrar trabajo de IA", "submission_id", submissionID, "error", err)
	}
}

// indica si la entrega aun necesita propuesta de la IA
func (s *Store) NeedsAIDraft(submissionID string) (bool, error) {
	var status string
	var aiAt, discarded sql.NullString // fechas de propuesta y descarte
	err := s.db.QueryRow(`SELECT status, ai_at, ai_discarded_at FROM reviews WHERE submission_id = ?`, submissionID).
		Scan(&status, &aiAt, &discarded)
	if errors.Is(err, sql.ErrNoRows) { // sin revision todavia
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return status != ReviewReturned && !aiAt.Valid && !discarded.Valid, nil // no devuelta, sin propuesta y sin descarte
}

// estado en la cola de varias entregas
func (s *Store) JobStates(submissionIDs []string) map[string]string {
	out := map[string]string{} // estado por entrega
	if len(submissionIDs) == 0 { // nada que consultar
		return out
	}
	args, ph := inArgs(submissionIDs) // argumentos del IN
	rows, err := s.db.Query(`SELECT submission_id, status FROM ai_jobs WHERE submission_id IN (`+ph+`)`, args...)
	if err != nil {
		slog.Error("estado de la cola de IA", "error", err)
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id, st string
		if err := rows.Scan(&id, &st); err != nil {
			return out
		}
		out[id] = st
	}
	return out
}

// estado de una entrega en la cola para el panel de revision
type JobState struct {
	Status string `json:"status"` // estado
	Attempts int `json:"attempts"` // intentos
	Error string `json:"error,omitempty"` // ultimo error
	EnqueuedAt time.Time `json:"enqueued_at"` // cuando entro
	Ahead int `json:"ahead"` // trabajos antes en la cola
}

// estado en la cola de una entrega del profesor
func (s *Store) JobFor(teacherID, submissionID string) (*JobState, error) {
	if err := ownedOfficial(s.db, teacherID, submissionID); err != nil { // la entrega debe ser de una clase del profesor
		return nil, err
	}
	var j JobState
	var enq string
	err := s.db.QueryRow(`SELECT status, attempts, error, enqueued_at,
			(SELECT COUNT(*) FROM ai_jobs o WHERE o.status IN ('pendiente', 'procesando') AND o.enqueued_at < j.enqueued_at)
		FROM ai_jobs j WHERE submission_id = ?`, submissionID).Scan(&j.Status, &j.Attempts, &j.Error, &enq, &j.Ahead) // cuenta cuantos van antes
	if errors.Is(err, sql.ErrNoRows) { // nunca entro a la cola
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	j.EnqueuedAt = parseTime(enq) // fecha
	return &j, nil
}

// trabajos fallidos de una clase
type FailedJobs struct {
	GroupID string `json:"group_id"` // clase
	GroupName string `json:"group_name"` // nombre de la clase
	CourseName string `json:"course_name"` // materia
	Failed int `json:"failed"` // cuantos fallaron
	LastError string `json:"last_error"` // ultimo error
	LastAt *time.Time `json:"last_at,omitempty"` // cuando fue el ultimo
}

// resumen de la cola para el profesor
type QueueOverview struct {
	Pending int `json:"pending"` // pendientes
	Running int `json:"running"` // en proceso
	Failed []FailedJobs `json:"failed"` // fallidos por clase
}

// resumen de la cola de todas las materias del profesor
func (s *Store) TeacherQueue(teacherID string) (*QueueOverview, error) {
	out := &QueueOverview{Failed: []FailedJobs{}} // lista vacia en vez de nil
	err := s.db.QueryRow(`SELECT COUNT(*) FILTER (WHERE j.status = 'pendiente'), COUNT(*) FILTER (WHERE j.status = 'procesando')
		FROM ai_jobs j
		JOIN submissions s ON s.id = j.submission_id
		JOIN class_groups g ON g.id = s.group_id
		JOIN courses c ON c.id = g.course_id
		WHERE c.id IN (SELECT course_id FROM course_staff WHERE teacher_id = ?)`, teacherID).Scan(&out.Pending, &out.Running) // cuenta pendientes y en proceso
	if err != nil {
		return nil, err
	}
	// fallidos sin mas reintentos agrupados por clase
	rows, err := s.db.Query(`SELECT g.id, g.name, c.name, COUNT(*), MAX(j.finished_at),
			(SELECT j2.error FROM ai_jobs j2 JOIN submissions s2 ON s2.id = j2.submission_id
				WHERE s2.group_id = g.id AND j2.status = 'error' ORDER BY j2.finished_at DESC LIMIT 1)
		FROM ai_jobs j
		JOIN submissions s ON s.id = j.submission_id
		JOIN class_groups g ON g.id = s.group_id
		JOIN courses c ON c.id = g.course_id
		WHERE c.id IN (SELECT course_id FROM course_staff WHERE teacher_id = ?) AND j.status = 'error' AND j.attempts >= ?
		GROUP BY g.id, c.name ORDER BY MAX(j.finished_at) DESC`, teacherID, MaxJobAttempts)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var f FailedJobs
		var last sql.NullString
		if err := rows.Scan(&f.GroupID, &f.GroupName, &f.CourseName, &f.Failed, &last, &f.LastError); err != nil {
			return nil, err
		}
		f.LastAt = timePtr(last) // fecha del ultimo fallo
		out.Failed = append(out.Failed, f)
	}
	return out, rows.Err()
}

// vuelve a poner en la cola los trabajos fallidos de una clase
func (s *Store) RetryFailedJobs(teacherID, groupID string) (int64, error) {
	if _, err := s.ownedGroup(s.db, teacherID, groupID); err != nil { // la clase debe ser del profesor
		return 0, err
	}
	res, err := s.db.Exec(`UPDATE ai_jobs SET status = 'pendiente', attempts = 0, error = ''
		WHERE status = 'error' AND submission_id IN (SELECT id FROM submissions WHERE group_id = ?)`, groupID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected() // cuantos se reintentaran
}

// texto corto de un error para guardarlo
func JobError(err error) string {
	msg := strings.TrimSpace(err.Error())
	if len(msg) > 300 { // recorta mensajes largos
		msg = strings.ToValidUTF8(msg[:300], "")
	}
	return msg
}

// indica si la cola lleva mucho sin avanzar, lo usa /api/health
func (s *Store) QueueStalled(now time.Time, after time.Duration) (bool, error) {
	var oldest, last sql.NullString // trabajo pendiente mas viejo y ultimo terminado
	if err := s.db.QueryRow(`SELECT (SELECT MIN(enqueued_at) FROM ai_jobs WHERE status IN ('pendiente', 'procesando')),
		(SELECT MAX(finished_at) FROM ai_jobs)`).Scan(&oldest, &last); err != nil {
		return false, err
	}
	cutoff := now.Add(-after) // limite de espera
	if !oldest.Valid || parseTime(oldest.String).After(cutoff) { // no hay pendientes viejos
		return false, nil
	}
	return !last.Valid || parseTime(last.String).Before(cutoff), nil // esta trabada si tampoco ha terminado nada desde entonces
}
