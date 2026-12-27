package auth

import (
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// estados y origen de una revision
const (
	ReviewDraft = "draft" // borrador que solo ve el profesor
	ReviewReturned = "returned" // devuelta al estudiante
	OriginAI = "ia" // texto de la IA sin cambios
	OriginAIEdited = "ia_editada" // texto de la IA editado
	OriginTeacher = "docente" // texto del profesor
	maxReviewMs = 2 * 60 * 60 * 1000 // tope de 2 horas por cada suma de tiempo
)

// errores de revision
var (
	ErrAlreadyReturned = errors.New("la revisión ya se devolvió al estudiante") // ya devuelta
	ErrNoAIDraft = errors.New("no hay una propuesta de la IA para descartar") // no hay propuesta
)

// Review: propuesta de la IA (solo la ve el profesor) 
type Review struct {
	SubmissionID string `json:"submission_id"` // entrega
	TeacherID string `json:"teacher_id"` // profesor dueño de la materia
	AIFeedback string `json:"ai_feedback,omitempty"` // retroalimentacion propuesta por la IA
	AIGrade *float64 `json:"ai_grade,omitempty"` // nota propuesta
	AIReason string `json:"ai_reason,omitempty"` // justificacion de la IA
	AIConfidence string `json:"ai_confidence,omitempty"` // confianza de la IA
	AIAt *time.Time `json:"ai_at,omitempty"` // cuando se genero la propuesta
	Feedback string `json:"feedback"` // retroalimentacion del profesor
	Grade *float64 `json:"grade,omitempty"` // nota del profesor
	Status string `json:"status"` // borrador o devuelta
	ReturnedAt *time.Time `json:"returned_at,omitempty"` // cuando se devolvio
	UpdatedAt time.Time `json:"updated_at"` // ultima modificacion
	RAEs []ReviewRAE `json:"raes"` // niveles por RAE
	AIDiscardedAt *time.Time `json:"ai_discarded_at,omitempty"` // cuando se descarto la propuesta
	Origin string `json:"origin,omitempty"` // origen del texto final
	ReviewMs int64 `json:"review_ms"` // tiempo de revision acumulado
	AIMinutes *int `json:"ai_minutes,omitempty"` // minutos estimados por la IA
	AIModel string `json:"ai_model,omitempty"` // modelo que genero la propuesta
	AIPrompt string `json:"ai_prompt,omitempty"` // version de los prompts
	Criteria []ReviewCriterion `json:"criteria"` // puntajes por criterio
}

// propuesta de la IA lista para guardar
type AIDraft struct {
	Feedback string // retroalimentacion
	Grade *float64 // nota
	Reason string // justificacion
	Confidence string // confianza
	Levels map[string]string // niveles por id de RAE
	Minutes int // minutos estimados
	Model string // modelo
	Prompt string // version de prompts
}

// decide si el texto final es de la IA, editado o del profesor
func (r *Review) origin() string {
	switch {
	case r.AIAt == nil || r.AIFeedback == "": // no hubo propuesta
		return OriginTeacher
	case strings.TrimSpace(r.Feedback) == strings.TrimSpace(r.AIFeedback): // igual a la propuesta
		return OriginAI
	default: // la cambio
		return OriginAIEdited
	}
}


// estado resumido de una revision para las listas
type ReviewState struct {
	Status string `json:"status"` // estado
	Grade *float64 `json:"grade,omitempty"` // nota
}


// indica de donde viene la nota para mostrarlo en el panel
func (r *Review) GradeSource() string {
	switch {
	case r.Grade == nil: // sin nota
		return ""
	case r.AIGrade != nil && *r.AIGrade == *r.Grade && r.Status != ReviewReturned: // aun es la de la IA sin confirmar
		return ""
	case r.AIGrade != nil && *r.AIGrade == *r.Grade: // el profesor confirmo la de la IA
		return "ai_confirmed"
	default: // la puso el profesor
		return "profesor"
	}
}

// revision tal como la ve el estudiante
type StudentReview struct {
	Feedback string `json:"feedback"` // retroalimentacion
	Grade *float64 `json:"grade,omitempty"` // nota
	ReturnedAt *time.Time `json:"returned_at"` // fecha de devolucion
	AIAssisted bool `json:"ai_assisted"` // transparencia: hubo apoyo de IA
	RAEs []StudentRAE `json:"raes,omitempty"` // niveles por RAE
	Origin string `json:"origin,omitempty"` // origen del texto
	TeacherName string `json:"teacher_name,omitempty"` // quien la aprobo
	Understood string `json:"understood,omitempty"` // si dijo que la entendio
	Criteria []ReviewCriterion `json:"criteria,omitempty"` // puntajes por criterio
}

// ownedOfficial comprueba que la entrega existe, es oficial y es de una clase del profesor.
func ownedOfficial(q querier, teacherID, submissionID string) error {
	var n int
	err := q.QueryRow(`SELECT COUNT(*) FROM submissions s
		JOIN class_groups g ON g.id = s.group_id
		JOIN courses c ON c.id = g.course_id
		WHERE s.id = ? AND s.kind = 'official' AND c.id IN (SELECT course_id FROM course_staff WHERE teacher_id = ?)`, submissionID, teacherID).Scan(&n)
	if err != nil {
		return err
	}
	if n == 0 { // no es del profesor
		return ErrNotFound
	}
	return nil
}

// loadReview devuelve la revisión guardada, o una vacía en borrador si aún no existe.
func loadReview(q querier, teacherID, submissionID string) (*Review, error) {
	r := &Review{SubmissionID: submissionID, TeacherID: teacherID, Status: ReviewDraft} // revision vacia
	var aiGrade, grade sql.NullFloat64 // notas que pueden ser NULL
	var aiMinutes sql.NullInt64 // minutos que pueden ser NULL
	var aiAt, returnedAt, discarded sql.NullString // fechas que pueden ser NULL
	var updated string
	err := q.QueryRow(`SELECT teacher_id, ai_feedback, ai_grade, ai_reason, ai_confidence, ai_at,
			feedback, grade, status, returned_at, updated_at, ai_discarded_at, feedback_origin, review_ms, ai_minutes, ai_model, ai_prompt
		FROM reviews WHERE submission_id = ?`, submissionID).Scan(&r.TeacherID, &r.AIFeedback, &aiGrade,
		&r.AIReason, &r.AIConfidence, &aiAt, &r.Feedback, &grade, &r.Status, &returnedAt, &updated,
		&discarded, &r.Origin, &r.ReviewMs, &aiMinutes, &r.AIModel, &r.AIPrompt)
	if errors.Is(err, sql.ErrNoRows) { // aun no existe
		return r, nil
	}
	if err != nil {
		return nil, err
	}
	r.AIGrade, r.AIAt, r.Grade, r.ReturnedAt = floatPtr(aiGrade), timePtr(aiAt), floatPtr(grade), timePtr(returnedAt) // convierte los NULL
	r.UpdatedAt, r.AIDiscardedAt = parseTime(updated), timePtr(discarded)
	if aiMinutes.Valid { // hay minutos estimados
		m := int(aiMinutes.Int64)
		r.AIMinutes = &m
	}
	return r, nil
}

// saveReview inserta o actualiza la revisión completa.
func saveReview(q querier, r *Review) error {
	_, err := q.Exec(`INSERT INTO reviews (submission_id, teacher_id, ai_feedback, ai_grade, ai_reason,
			ai_confidence, ai_at, feedback, grade, status, returned_at, updated_at, ai_discarded_at, feedback_origin, review_ms, ai_minutes, ai_model, ai_prompt)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(submission_id) DO UPDATE SET
			teacher_id = excluded.teacher_id, ai_feedback = excluded.ai_feedback, ai_grade = excluded.ai_grade,
			ai_reason = excluded.ai_reason, ai_confidence = excluded.ai_confidence, ai_at = excluded.ai_at,
			feedback = excluded.feedback, grade = excluded.grade, status = excluded.status,
			returned_at = excluded.returned_at, updated_at = excluded.updated_at,
			ai_discarded_at = excluded.ai_discarded_at, feedback_origin = excluded.feedback_origin, review_ms = excluded.review_ms,
			ai_minutes = excluded.ai_minutes, ai_model = excluded.ai_model, ai_prompt = excluded.ai_prompt`,
		r.SubmissionID, r.TeacherID, r.AIFeedback, floatArg(r.AIGrade), r.AIReason, r.AIConfidence,
		fmtTimePtr(r.AIAt), r.Feedback, floatArg(r.Grade), r.Status, fmtTimePtr(r.ReturnedAt), fmtTime(r.UpdatedAt),
		fmtTimePtr(r.AIDiscardedAt), r.Origin, r.ReviewMs, intArg(r.AIMinutes), r.AIModel, r.AIPrompt) // si existe se actualiza toda la fila
	return err
}

// ReviewForTeacher devuelve la revisión de una entrega oficial del profesor.
func (s *Store) ReviewForTeacher(teacherID, submissionID string) (*Review, error) {
	if err := ownedOfficial(s.db, teacherID, submissionID); err != nil { // la entrega debe ser del profesor
		return nil, err
	}
	r, err := loadReview(s.db, teacherID, submissionID) // revision guardada
	if err != nil {
		return nil, err
	}
	if r.RAEs, err = reviewRAEs(s.db, submissionID); err != nil { // niveles por RAE
		return nil, err
	}
	if r.Criteria, err = reviewCriteria(s.db, submissionID); err != nil { // puntajes
		return nil, err
	}
	return r, nil
}

// ReviewStates devuelve el estado de revisión de las entregas indicadas (las que no
// tienen revisión no aparecen en el mapa).
func (s *Store) ReviewStates(submissionIDs []string) map[string]ReviewState {
	out := map[string]ReviewState{} // estado por entrega
	if len(submissionIDs) == 0 { // nada que consultar
		return out
	}
	args := make([]any, len(submissionIDs)) // argumentos del IN
	for i, id := range submissionIDs {
		args[i] = id
	}
	ph := strings.TrimSuffix(strings.Repeat("?, ", len(args)), ", ") // un ? por entrega
	rows, err := s.db.Query(`SELECT submission_id, status, grade FROM reviews WHERE submission_id IN (`+ph+`)`, args...)
	if err != nil {
		slog.Error("estado de revisiones", "error", err)
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var st ReviewState
		var grade sql.NullFloat64
		if err := rows.Scan(&id, &st.Status, &grade); err != nil {
			slog.Error("estado de revisiones", "error", err)
			return out
		}
		st.Grade = floatPtr(grade) // nota
		out[id] = st
	}
	return out
}

// updateReview carga la revisión, la modifica con change y la guarda, todo en una transacción.
func (s *Store) updateReview(teacherID, submissionID string, change func(r *Review, now time.Time) error, levels func(q querier, r *Review) error, audit func(q querier, before, after *Review) error) (*Review, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := ownedOfficial(tx, teacherID, submissionID); err != nil { // la entrega debe ser del profesor
		return nil, err
	}
	r, err := loadReview(tx, teacherID, submissionID) // revision actual
	if err != nil {
		return nil, err
	}
	before := *r // copia del estado anterior para la bitacora
	now := time.Now().UTC() // hora del cambio
	if err := change(r, now); err != nil { // aplica el cambio
		return nil, err
	}
	r.UpdatedAt = now
	if err := saveReview(tx, r); err != nil { // guarda la revision
		return nil, err
	}
	if levels != nil { // guarda niveles y puntajes si aplica
		if err := levels(tx, r); err != nil {
			return nil, err
		}
	}
	if audit != nil { // registra en la bitacora si aplica
		if err := audit(tx, &before, r); err != nil {
			return nil, err
		}
	}
	if r.RAEs, err = reviewRAEs(tx, submissionID); err != nil { // niveles actualizados
		return nil, err
	}
	if r.Criteria, err = reviewCriteria(tx, submissionID); err != nil { // puntajes actualizados
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return r, nil
}

// nota como texto con un decimal
func gradeText(g *float64) string {
	if g == nil {
		return "sin nota"
	}
	return fmt.Sprintf("%.1f", *g)
}

// describe el origen del texto para la bitacora
func originText(origin string) string {
	switch origin {
	case OriginAI:
		return "texto de la IA aprobado sin cambios"
	case OriginAIEdited:
		return "texto de la IA editado por el profesor"
	}
	return "texto escrito por el profesor"
}

// guarda una propuesta de la IA, actorID vacio significa que la genero la cola automatica
func (s *Store) saveAIDraft(teacherID, actorID, submissionID string, d AIDraft) (*Review, error) {
	return s.updateReview(teacherID, submissionID, func(r *Review, now time.Time) error {
		if actorID == "" && (r.Status == ReviewReturned || r.AIDiscardedAt != nil) { // la cola no pisa revisiones devueltas ni descartadas
			return ErrAlreadyReturned
		}
		r.AIFeedback, r.AIGrade, r.AIReason, r.AIConfidence, r.AIAt = d.Feedback, d.Grade, d.Reason, d.Confidence, &now // datos de la propuesta
		r.AIModel, r.AIPrompt, r.AIMinutes = d.Model, d.Prompt, nil // modelo y version
		if d.Minutes > 0 { // hay estimacion
			minutes := d.Minutes
			r.AIMinutes = &minutes
		}
		r.AIDiscardedAt = nil // una propuesta nueva anula el descarte anterior
		if r.Status != ReviewReturned && r.Feedback == "" { // precarga el formulario si esta vacio
			r.Feedback, r.Grade = d.Feedback, d.Grade
		}
		return nil
	}, func(q querier, r *Review) error {
		return saveAILevels(q, submissionID, d.Levels, r.Status != ReviewReturned) // niveles propuestos
	}, func(q querier, _, r *Review) error {
		detail := "Nota propuesta " + gradeText(r.AIGrade) // texto de la bitacora
		if d.Confidence != "" { // agrega la confianza
			detail += " · confianza " + d.Confidence
		}
		return logAudit(q, actorID, AuditAIDraft, "", submissionID, detail)
	})
}

// SaveAIDraft guarda la propuesta de la IA y, si el profesor aún no escribió nada,
// precarga su formulario con ella.
func (s *Store) SaveAIDraft(teacherID, submissionID string, d AIDraft) (*Review, error) {
	return s.saveAIDraft(teacherID, teacherID, submissionID, d)
}

// guarda la propuesta generada por la cola automatica
func (s *Store) SaveAutoAIDraft(teacherID, submissionID string, d AIDraft) (*Review, error) {
	return s.saveAIDraft(teacherID, "", submissionID, d)
}

// SaveTeacherReview guarda la decisión del profesor; returnIt la hace visible al estudiante.
func (s *Store) SaveTeacherReview(teacherID, submissionID, feedback string, grade *float64, returnIt bool, levels map[string]string, scores map[string]float64) (*Review, error) {
	return s.updateReview(teacherID, submissionID, func(r *Review, now time.Time) error {
		r.Feedback, r.Grade = feedback, grade // texto y nota del profesor
		if returnIt { // la devuelve al estudiante
			r.Status, r.ReturnedAt = ReviewReturned, &now
		}
		r.Origin = r.origin() // calcula el origen
		return nil
	}, func(q querier, r *Review) error {
		if err := saveCriteriaScores(q, submissionID, scores); err != nil { // puntajes por criterio
			return err
		}
		return saveTeacherLevels(q, submissionID, levels) // niveles por RAE
	}, func(q querier, before, r *Review) error {
		action := AuditDraftSaved // por defecto solo guardo el borrador
		switch {
		case returnIt && before.Status == ReviewReturned: // ya estaba devuelta y la actualizo
			action = AuditReturnedUpdated
		case returnIt: // la devolvio por primera vez
			action = AuditApproved
		case before.Status == ReviewReturned: // cambio una devuelta sin volver a devolverla
			action = AuditReturnedUpdated
		}
		detail := "Nota " + gradeText(r.Grade) // texto de la bitacora
		if before.Status == ReviewReturned && gradeText(before.Grade) != gradeText(r.Grade) { // muestra el cambio de nota
			detail = "Nota " + gradeText(before.Grade) + " → " + gradeText(r.Grade)
		} else if r.AIGrade != nil && gradeText(r.AIGrade) != gradeText(r.Grade) { // muestra la nota que proponia la IA
			detail += " (la IA proponía " + gradeText(r.AIGrade) + ")"
		}
		detail += " · " + originText(r.Origin)
		changed := before.Feedback != r.Feedback || gradeText(before.Grade) != gradeText(r.Grade) // hubo cambio real
		if action == AuditDraftSaved && !changed { // un guardado sin cambios no se registra
			return nil
		}
		if err := logAudit(q, teacherID, action, "", submissionID, detail); err != nil {
			return err
		}
		switch {
		case action == AuditApproved: // avisa que se devolvio
			return notifyStudent(q, submissionID, NoticeReviewReturned, "Tu profesor devolvió la revisión de")
		case action == AuditReturnedUpdated && changed: // avisa que se actualizo
			return notifyStudent(q, submissionID, NoticeReviewUpdated, "Tu profesor actualizó la revisión de")
		}
		return nil
	})
}

// descarta la propuesta de la IA y limpia lo que precargo
func (s *Store) DiscardAIDraft(teacherID, submissionID string) (*Review, error) {
	return s.updateReview(teacherID, submissionID, func(r *Review, now time.Time) error {
		if r.Status == ReviewReturned { // ya devuelta
			return ErrAlreadyReturned
		}
		if r.AIAt == nil { // no hay propuesta
			return ErrNoAIDraft
		}
		if strings.TrimSpace(r.Feedback) == strings.TrimSpace(r.AIFeedback) { // si el profesor no la cambio se borra del formulario
			r.Feedback = ""
			if gradeText(r.Grade) == gradeText(r.AIGrade) { // la nota tambien si era la de la IA
				r.Grade = nil
			}
		}
		r.AIFeedback, r.AIGrade, r.AIReason, r.AIConfidence, r.AIAt, r.AIMinutes = "", nil, "", "", nil, nil // borra la propuesta
		r.AIDiscardedAt = &now // marca el descarte para que la cola no genere otra
		return nil
	}, func(q querier, r *Review) error {
		_, err := q.Exec(`UPDATE review_raes SET ai_level = '' WHERE submission_id = ?`, submissionID) // borra los niveles propuestos
		return err
	}, func(q querier, before, _ *Review) error {
		return logAudit(q, teacherID, AuditAIDiscarded, "", submissionID, "Descartó la propuesta (nota propuesta "+gradeText(before.AIGrade)+")")
	})
}

// convierte *int en un valor para SQL, NULL si es nil
func intArg(n *int) any {
	if n == nil {
		return nil
	}
	return *n
}

// suma tiempo de revision del profesor a una entrega
func (s *Store) AddReviewTime(teacherID, submissionID string, ms int64) (int64, error) {
	if ms <= 0 { // nada que sumar
		return 0, nil
	}
	ms = min(ms, maxReviewMs) // limita valores exagerados
	if err := ownedOfficial(s.db, teacherID, submissionID); err != nil { // la entrega debe ser del profesor
		return 0, err
	}
	_, err := s.db.Exec(`INSERT INTO reviews (submission_id, teacher_id, status, updated_at, review_ms) VALUES (?, ?, 'draft', ?, ?)
		ON CONFLICT(submission_id) DO UPDATE SET review_ms = reviews.review_ms + excluded.review_ms`,
		submissionID, teacherID, fmtTime(time.Now()), ms) // crea la revision si no existe o suma el tiempo
	return ms, err
}
