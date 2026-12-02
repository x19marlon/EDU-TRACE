package auth

import (
	"database/sql"
	"errors"
	"time"
)

// modos de IA de una clase y motivo de bloqueo
const (
	AIModeSupervised = "supervisada" // la IA solo propone al profesor
	AIModeImmediate = "inmediata" // el estudiante puede pedir retroalimentacion directa
	AIBlockEvaluation = "evaluacion" // bloqueo por una evaluacion abierta
)

// evaluacion abierta que bloquea la IA
type OpenEvaluation struct {
	Title string `json:"title"` // titulo del taller
	Until time.Time `json:"until"` // hasta cuando dura el bloqueo
}

// motivo por el que un estudiante no puede usar la IA
type AIBlock struct {
	Code string // supervisada o evaluacion
	Evaluation *OpenEvaluation // evaluacion que bloquea, si aplica
}

const evaluationUntil = `CASE WHEN a.allow_late = 1 AND a.late_until IS NOT NULL THEN a.late_until ELSE a.due_at END` // fin real del taller, contando la entrega tardia

// busca la evaluacion abierta que termina mas tarde con la condicion dada
func openEvaluation(q querier, where string, args ...any) (*OpenEvaluation, error) {
	var e OpenEvaluation
	var until string
	err := q.QueryRow(`SELECT a.title, `+evaluationUntil+` FROM assignments a
		WHERE a.evaluation = 1 AND `+evaluationUntil+` > ? AND `+where+`
		ORDER BY `+evaluationUntil+` DESC LIMIT 1`, append([]any{fmtTime(time.Now())}, args...)...).Scan(&e.Title, &until)
	if errors.Is(err, sql.ErrNoRows) { // no hay evaluaciones abiertas
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	e.Until = parseTime(until) // fecha de fin
	return &e, nil
}

var ErrInvalidAIMode = errors.New("el modo de IA debe ser «supervisada» o «inmediata»") // modo desconocido

// cambia el modo de IA de una clase y lo registra en la bitacora
func (s *Store) SetGroupAIMode(teacherID, groupID, mode string) error {
	if mode != AIModeSupervised && mode != AIModeImmediate { // valida el modo
		return ErrInvalidAIMode
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	g, err := s.ownedGroup(tx, teacherID, groupID) // la clase debe ser del profesor
	if err != nil {
		return err
	}
	if g.AIMode == mode { // no hay cambio
		return nil
	}
	if _, err := tx.Exec(`UPDATE class_groups SET ai_mode = ? WHERE id = ?`, mode, groupID); err != nil { // guarda el modo
		return err
	}
	if err := logAudit(tx, teacherID, AuditAIMode, groupID, "", "Retroalimentación de IA para el estudiante: "+g.AIMode+" → "+mode); err != nil { // registra el cambio
		return err
	}
	return tx.Commit()
}

// indica si el estudiante tiene bloqueada la IA y por que, nil si puede usarla
func (s *Store) StudentAIBlock(studentID, assignmentID string) (*AIBlock, error) {
	exam, err := openEvaluation(s.db, `a.group_id IN (SELECT group_id FROM group_students WHERE student_id = ?)`, studentID) // evaluacion abierta en cualquiera de sus clases
	if err != nil {
		return nil, err
	}
	if exam != nil { // la evaluacion bloquea primero
		return &AIBlock{Code: AIBlockEvaluation, Evaluation: exam}, nil
	}
	allowed, err := s.studentAIAllowed(studentID, assignmentID) // revisa el modo de sus clases
	if err != nil || allowed { // error o permitido
		return nil, err
	}
	return &AIBlock{Code: AIModeSupervised}, nil // bloqueado por modo supervisado
}

// la IA esta permitida si ninguna clase relevante esta en modo supervisado
func (s *Store) studentAIAllowed(studentID, assignmentID string) (bool, error) {
	var supervised int // clases supervisadas encontradas
	var err error
	if assignmentID != "" { // con taller se revisa solo la clase del taller
		err = s.db.QueryRow(`SELECT COUNT(*) FROM assignments a
			JOIN class_groups g ON g.id = a.group_id
			JOIN group_students gs ON gs.group_id = g.id
			WHERE a.id = ? AND gs.student_id = ? AND g.ai_mode = 'supervisada'`, assignmentID, studentID).Scan(&supervised)
	} else { // sin taller se revisan todas sus clases abiertas
		err = s.db.QueryRow(`SELECT COUNT(*) FROM group_students gs
			JOIN class_groups g ON g.id = gs.group_id
			JOIN courses c ON c.id = g.course_id
			WHERE gs.student_id = ? AND g.ai_mode = 'supervisada' AND c.closed_at IS NULL`, studentID).Scan(&supervised)
	}
	return supervised == 0, err // permitido si no hay ninguna supervisada
}

// clase a la que pertenece un taller, vacio si no existe
func (s *Store) AssignmentGroup(assignmentID string) string {
	var groupID string
	if err := s.db.QueryRow(`SELECT group_id FROM assignments WHERE id = ?`, assignmentID).Scan(&groupID); err != nil {
		return ""
	}
	return groupID
}

// clase a la que pertenece una entrega, vacio si no existe
func (s *Store) SubmissionGroup(submissionID string) string {
	var groupID string
	if err := s.db.QueryRow(`SELECT group_id FROM submissions WHERE id = ?`, submissionID).Scan(&groupID); err != nil {
		return ""
	}
	return groupID
}
