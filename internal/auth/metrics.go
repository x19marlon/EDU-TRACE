package auth

import (
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"time"
)

// registro de una peticion a la IA para las metricas
type AIRequest struct {
	Kind string // tipo de peticion
	GroupID string // clase
	Role Role // rol de quien la pidio
	FirstMs int64 // tiempo hasta la primera palabra
	TotalMs int64 // tiempo total
	OK bool // termino sin error
	SectionsOK *bool // la respuesta traia las tres secciones
	QualityOK *bool // la respuesta traia la calidad del codigo
	Error string // error si fallo
	Model string // modelo usado
	PromptVersion string // version de los prompts
}

// tipos de peticion a la IA
const (
	AIKindFormal = "retro_formal" // retroalimentacion formal
	AIKindInformal = "retro_informal" // retroalimentacion informal
	AIKindChat = "chat" // mensaje del chat
	AIKindHint = "pista" // pista graduada
	AIKindDraft = "propuesta" // propuesta pedida por el profesor
	AIKindAutoDraft = "propuesta_auto" // propuesta de la cola automatica
	AIKindAnalysis = "analisis" // analisis del proceso de un estudiante
)

// guarda una peticion a la IA, si falla solo se registra en el log
func (s *Store) RecordAIRequest(r AIRequest) {
	var first, sections, quality any // NULL si no aplican
	if r.FirstMs > 0 { // hubo primera palabra
		first = r.FirstMs
	}
	if r.SectionsOK != nil { // se revisaron las secciones
		sections = *r.SectionsOK
	}
	if r.QualityOK != nil { // se reviso la calidad
		quality = *r.QualityOK
	}
	if _, err := s.db.Exec(`INSERT INTO ai_requests (at, kind, group_id, role, first_token_ms, total_ms, ok, sections_ok, quality_ok, error, model, prompt_version)
		VALUES (?, ?, (SELECT id FROM class_groups WHERE id = ?), ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		fmtTime(time.Now()), r.Kind, r.GroupID, string(r.Role), first, r.TotalMs, r.OK, sections, quality, r.Error, r.Model, r.PromptVersion); err != nil { // la subconsulta deja NULL si la clase no existe
		slog.Error("registrar petición a la IA", "error", err)
	}
}

// metas de tiempos de la materia
type Thresholds struct {
	ReviewMinutes *float64 `json:"review_minutes"` // minutos maximos por revision
	BatchHours *float64 `json:"batch_hours"` // horas maximas para que la IA procese un taller
	FeedbackHours *float64 `json:"feedback_hours"` // horas maximas hasta devolver la revision
}

// metas por defecto
const (
	DefaultBatchHours = 5.0 // 5 horas para la cola
	DefaultFeedbackHours = 5.0 // 5 horas para devolver
)

var ErrInvalidThreshold = errors.New("cada umbral debe ser un número mayor que 0 y menor que 10000") // meta fuera de rango

// revisa que cada meta este en rango
func (t Thresholds) validate() error {
	for _, v := range []*float64{t.ReviewMinutes, t.BatchHours, t.FeedbackHours} {
		if v != nil && (math.IsNaN(*v) || *v <= 0 || *v >= 10000) { // nil significa sin meta
			return ErrInvalidThreshold
		}
	}
	return nil
}

// guarda las metas de una materia del profesor
func (s *Store) SetCourseThresholds(teacherID, courseID string, t Thresholds) error {
	if err := t.validate(); err != nil {
		return err
	}
	return affected(s.db.Exec(`UPDATE courses SET review_minutes_max = ?, batch_hours_max = ?, feedback_hours_max = ?
		WHERE id = ? AND id IN (SELECT course_id FROM course_staff WHERE teacher_id = ?)`, floatArg(t.ReviewMinutes), floatArg(t.BatchHours), floatArg(t.FeedbackHours), courseID, teacherID))
}

// estadisticas de una lista de tiempos
type Stat struct {
	Count int `json:"count"` // cantidad de datos
	AvgMs int64 `json:"avg_ms"` // promedio
	P50Ms int64 `json:"p50_ms"` // mediana
	P90Ms int64 `json:"p90_ms"` // percentil 90
	MaxMs int64 `json:"max_ms"` // maximo
	Over int `json:"over"` // cuantos superan la meta
}

// calcula promedio, percentiles y cuantos superan el limite
func newStat(values []int64, limitMs int64) Stat {
	st := Stat{Count: len(values)}
	if len(values) == 0 { // sin datos
		return st
	}
	sort.Slice(values, func(i, j int) bool { return values[i] < values[j] }) // ordena de menor a mayor
	var sum int64
	for _, v := range values {
		sum += v
		if limitMs > 0 && v > limitMs { // supera la meta
			st.Over++
		}
	}
	rank := func(p float64) int64 { return values[int(math.Ceil(p*float64(len(values))))-1] } // percentil por rango
	st.AvgMs, st.P50Ms, st.P90Ms, st.MaxMs = sum/int64(len(values)), rank(0.5), rank(0.9), values[len(values)-1] // resultados
	return st
}

// convierte una meta en milisegundos, 0 si no hay meta
func limitMs(v *float64, unit time.Duration) int64 {
	if v == nil {
		return 0
	}
	return int64(*v * float64(unit/time.Millisecond))
}

// como va la cola de la IA para un taller
type BatchMetric struct {
	AssignmentID string `json:"assignment_id"` // taller
	Title string `json:"title"` // titulo
	Submissions int `json:"submissions"` // entregas en la cola
	Done int `json:"done"` // terminadas
	Failed int `json:"failed"` // fallidas
	Waiting int `json:"waiting"` // esperando
	WorstMs int64 `json:"worst_ms"` // la que mas tardo
	Finished bool `json:"finished"` // ya no hay pendientes
	Over bool `json:"over"` // supero la meta
}

// resumen de la cola de la clase
type QueueMetric struct {
	Pending int `json:"pending"` // pendientes
	Running int `json:"running"` // en proceso
	Done int `json:"done"` // terminadas
	Failed int `json:"failed"` // fallidas
	Skipped int `json:"skipped"` // omitidas
	Wait Stat `json:"wait"` // tiempo de espera
	Run Stat `json:"run"` // tiempo de generacion
}

// uso de la IA inmediata por los estudiantes
type InstantMetric struct {
	Requests int `json:"requests"` // peticiones
	Failures int `json:"failures"` // fallidas
	FirstToken Stat `json:"first_token"` // tiempo hasta la primera palabra
	Total Stat `json:"total"` // tiempo total
	SectionsChecked int `json:"sections_checked"` // respuestas revisadas
	SectionsOK int `json:"sections_ok"` // con las tres secciones
	QualityChecked int `json:"quality_checked"` // revisadas en calidad
	QualityOK int `json:"quality_ok"` // con la calidad completa
	Chats int `json:"chats"` // mensajes de chat
}

// que hizo el profesor con las propuestas
type Decisions struct {
	AI int `json:"ia"` // aprobo la de la IA sin cambios
	Edited int `json:"ia_editada"` // la edito
	Teacher int `json:"docente"` // escribio la suya
	Discarded int `json:"descartadas"` // descarto la propuesta
}

// indicadores de una clase para el profesor
type GroupMetrics struct {
	CourseID string `json:"course_id"` // materia
	CourseName string `json:"course_name"` // nombre de la materia
	AIMode string `json:"ai_mode"` // modo de IA
	Thresholds Thresholds `json:"thresholds"` // metas
	ReviewTime Stat `json:"review_time"` // tiempo de revision del profesor
	ReviewEstimate Stat `json:"review_estimate"` // tiempo estimado por la IA
	OverEstimate int `json:"over_estimate"` // revisiones que tardaron mas de lo estimado
	Turnaround Stat `json:"turnaround"` // tiempo desde la entrega hasta la devolucion
	PendingReviews int `json:"pending_reviews"` // revisiones pendientes
	PendingOver int `json:"pending_over"` // pendientes que ya superan la meta
	OldestPendingMs int64 `json:"oldest_pending_ms"` // antiguedad de la mas vieja
	Queue QueueMetric `json:"queue"` // cola de la IA
	Batches []BatchMetric `json:"batches"` // cola por taller
	Instant InstantMetric `json:"instant"` // IA inmediata
	Decisions Decisions `json:"decisions"` // decisiones del profesor
	Comprehension Comprehension `json:"comprehension"` // comprension de los estudiantes
}

// calcula todos los indicadores de una clase del profesor
func (s *Store) GroupMetrics(teacherID, groupID string) (*GroupMetrics, error) {
	m := &GroupMetrics{Batches: []BatchMetric{}} // lista vacia en vez de nil
	var review, batch, feedback sql.NullFloat64 // metas que pueden ser NULL
	err := s.db.QueryRow(`SELECT c.id, c.name, g.ai_mode, c.review_minutes_max, c.batch_hours_max, c.feedback_hours_max
		FROM class_groups g JOIN courses c ON c.id = g.course_id
		WHERE g.id = ? AND c.id IN (SELECT course_id FROM course_staff WHERE teacher_id = ?)`, groupID, teacherID).Scan(&m.CourseID, &m.CourseName, &m.AIMode, &review, &batch, &feedback) // la clase debe ser del profesor
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	m.Thresholds = Thresholds{ReviewMinutes: floatPtr(review), BatchHours: floatPtr(batch), FeedbackHours: floatPtr(feedback)} // metas guardadas
	if m.Thresholds.BatchHours == nil { // sin meta se usa la de por defecto
		hours := DefaultBatchHours
		m.Thresholds.BatchHours = &hours
	}
	if m.Thresholds.FeedbackHours == nil { // sin meta se usa la de por defecto
		hours := DefaultFeedbackHours
		m.Thresholds.FeedbackHours = &hours
	}
	now := time.Now().UTC() // hora actual
	if err := s.reviewMetrics(m, groupID, now); err != nil { // revisiones
		return nil, fmt.Errorf("métricas de revisión: %w", err)
	}
	if err := s.queueMetrics(m, groupID, now); err != nil { // cola
		return nil, fmt.Errorf("métricas de la cola: %w", err)
	}
	if err := s.instantMetrics(m, groupID); err != nil { // IA inmediata
		return nil, fmt.Errorf("métricas de la IA inmediata: %w", err)
	}
	if m.Comprehension, err = s.comprehension(groupID); err != nil { // comprension
		return nil, fmt.Errorf("comprensión: %w", err)
	}
	return m, nil
}

// indicadores de revisiones de las entregas oficiales
func (s *Store) reviewMetrics(m *GroupMetrics, groupID string, now time.Time) error {
	rows, err := s.db.Query(`SELECT s.created_at, r.status, r.returned_at, r.review_ms, r.feedback_origin, r.ai_discarded_at, r.ai_minutes
		FROM submissions s LEFT JOIN reviews r ON r.submission_id = s.id
		WHERE s.group_id = ? AND s.kind = 'official'`, groupID)
	if err != nil {
		return err
	}
	defer rows.Close()
	feedbackLimit := limitMs(m.Thresholds.FeedbackHours, time.Hour) // meta de devolucion en ms
	var reviewTimes, turnarounds, estimates []int64 // listas de tiempos
	for rows.Next() {
		var created string
		var status, returnedAt, origin, discarded sql.NullString // datos de la revision que pueden ser NULL
		var reviewMs, aiMinutes sql.NullInt64 // tiempos que pueden ser NULL
		if err := rows.Scan(&created, &status, &returnedAt, &reviewMs, &origin, &discarded, &aiMinutes); err != nil {
			return err
		}
		createdAt := parseTime(created) // fecha de la entrega
		if discarded.Valid { // se descarto la propuesta
			m.Decisions.Discarded++
		}
		if status.String != ReviewReturned || !returnedAt.Valid { // aun no se devuelve
			m.PendingReviews++
			age := now.Sub(createdAt).Milliseconds() // tiempo esperando
			if age > m.OldestPendingMs { // la mas vieja
				m.OldestPendingMs = age
			}
			if feedbackLimit > 0 && age > feedbackLimit { // ya supero la meta
				m.PendingOver++
			}
			continue
		}
		turnarounds = append(turnarounds, parseTime(returnedAt.String).Sub(createdAt).Milliseconds()) // tiempo hasta devolver
		if reviewMs.Int64 > 0 { // se midio el tiempo del profesor
			reviewTimes = append(reviewTimes, reviewMs.Int64)
			if aiMinutes.Valid { // la IA estimo minutos
				estimate := aiMinutes.Int64 * 60000 // minutos a ms
				estimates = append(estimates, estimate)
				if reviewMs.Int64 > estimate { // tardo mas de lo estimado
					m.OverEstimate++
				}
			}
		}
		switch origin.String { // origen de la retroalimentacion final
		case OriginAI:
			m.Decisions.AI++
		case OriginAIEdited:
			m.Decisions.Edited++
		default: // la escribio el profesor
			m.Decisions.Teacher++
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	m.ReviewTime = newStat(reviewTimes, limitMs(m.Thresholds.ReviewMinutes, time.Minute)) // estadisticas con la meta de revision
	m.ReviewEstimate = newStat(estimates, 0)
	m.Turnaround = newStat(turnarounds, feedbackLimit)
	return nil
}

// indicadores de la cola de la IA agrupados por taller
func (s *Store) queueMetrics(m *GroupMetrics, groupID string, now time.Time) error {
	rows, err := s.db.Query(`SELECT j.status, j.enqueued_at, j.started_at, j.finished_at,
			COALESCE(s.assignment_id, ''), COALESCE(a.title, '')
		FROM ai_jobs j
		JOIN submissions s ON s.id = j.submission_id
		LEFT JOIN assignments a ON a.id = s.assignment_id
		WHERE s.group_id = ? ORDER BY j.enqueued_at`, groupID)
	if err != nil {
		return err
	}
	defer rows.Close()
	batchLimit := limitMs(m.Thresholds.BatchHours, time.Hour) // meta de la cola en ms
	var waits, runs []int64 // esperas y duraciones
	index := map[string]int{} // posicion de cada taller en Batches
	for rows.Next() {
		var status, enq, assignmentID, title string
		var started, finished sql.NullString
		if err := rows.Scan(&status, &enq, &started, &finished, &assignmentID, &title); err != nil {
			return err
		}
		enqueued := parseTime(enq) // cuando entro a la cola
		i, ok := index[assignmentID] // busca el taller
		if !ok { // primer trabajo de este taller
			if title == "" { // entrega sin taller
				title = "Práctica libre"
			}
			i = len(m.Batches)
			index[assignmentID] = i
			m.Batches = append(m.Batches, BatchMetric{AssignmentID: assignmentID, Title: title, Finished: true})
		}
		b := &m.Batches[i] // grupo del taller
		b.Submissions++ // una entrega mas
		delay := now.Sub(enqueued).Milliseconds() // tiempo desde que entro
		switch status {
		case JobPending, JobRunning: // aun no termina
			b.Waiting++
			b.Finished = false
			if status == JobPending {
				m.Queue.Pending++
			} else {
				m.Queue.Running++
			}
		case JobDone: // terminada
			b.Done++
			m.Queue.Done++
		case JobFailed: // fallida
			b.Failed++
			m.Queue.Failed++
		default: // omitida
			m.Queue.Skipped++
		}
		if finished.Valid && status != JobPending && status != JobRunning { // si termino se usa la hora de fin
			delay = parseTime(finished.String).Sub(enqueued).Milliseconds()
		}
		if status != JobSkipped && delay > b.WorstMs { // la que mas tardo sin contar omitidas
			b.WorstMs = delay
		}
		if status == JobDone && started.Valid && finished.Valid { // separa espera y generacion
			startedAt := parseTime(started.String)
			waits = append(waits, startedAt.Sub(enqueued).Milliseconds())
			runs = append(runs, parseTime(finished.String).Sub(startedAt).Milliseconds())
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range m.Batches { // marca los talleres que superan la meta
		m.Batches[i].Over = batchLimit > 0 && m.Batches[i].WorstMs > batchLimit
	}
	m.Queue.Wait, m.Queue.Run = newStat(waits, 0), newStat(runs, 0) // estadisticas
	return nil
}

// indicadores de la IA que piden los estudiantes directamente
func (s *Store) instantMetrics(m *GroupMetrics, groupID string) error {
	rows, err := s.db.Query(`SELECT kind, first_token_ms, total_ms, ok, sections_ok, quality_ok FROM ai_requests
		WHERE group_id = ? AND kind IN (?, ?, ?, ?)`, groupID, AIKindFormal, AIKindInformal, AIKindChat, AIKindHint)
	if err != nil {
		return err
	}
	defer rows.Close()
	var firsts, totals []int64 // tiempos
	for rows.Next() {
		var kind string
		var first sql.NullInt64
		var total int64
		var ok bool
		var sections, quality sql.NullBool // revisiones que pueden no aplicar
		if err := rows.Scan(&kind, &first, &total, &ok, &sections, &quality); err != nil {
			return err
		}
		if kind == AIKindChat { // los chats solo se cuentan
			m.Instant.Chats++
			continue
		}
		m.Instant.Requests++ // una peticion mas
		if !ok { // fallo
			m.Instant.Failures++
			continue
		}
		totals = append(totals, total) // tiempo total
		if first.Valid { // tiempo hasta la primera palabra
			firsts = append(firsts, first.Int64)
		}
		if sections.Valid { // se revisaron las secciones
			m.Instant.SectionsChecked++
			if sections.Bool {
				m.Instant.SectionsOK++
			}
		}
		if quality.Valid { // se reviso la calidad
			m.Instant.QualityChecked++
			if quality.Bool {
				m.Instant.QualityOK++
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	m.Instant.FirstToken, m.Instant.Total = newStat(firsts, 0), newStat(totals, 0) // estadisticas
	return nil
}
