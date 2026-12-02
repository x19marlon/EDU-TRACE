package auth

import (
	"database/sql"
	"time"
)

// tipos de accion que se registran en la bitacora
const (
	AuditAIDraft = "propuesta_ia" // la IA genero una propuesta
	AuditAIDiscarded = "propuesta_descartada" // el profesor descarto la propuesta
	AuditDraftSaved = "borrador_guardado" // el profesor guardo un borrador
	AuditApproved = "aprobada" // el profesor aprobo y devolvio
	AuditReturnedUpdated = "devuelta_actualizada" // cambio una revision ya devuelta
	AuditAnnotationsSent = "anotaciones_enviadas" // un monitor envio marcas
	AuditAIMode = "modo_ia" // cambio el modo de IA
	AuditTestsRerun = "casos_reejecutados" // se volvieron a correr los casos
	AuditAssignmentCreated = "taller_creado" // taller nuevo
	AuditAssignmentUpdated = "taller_editado" // taller editado
	AuditAssignmentDeleted = "taller_eliminado" // taller borrado
	AuditTestsUpdated = "casos_actualizados" // casos de prueba cambiados
	SystemActorName = "EduTrace (IA)" // nombre cuando la accion la hace el sistema
	SystemActorRole = "sistema" // rol del sistema
	auditDefaultLimit = 200 // registros que se muestran por defecto
)

// un registro de la bitacora
type AuditEntry struct {
	ID int64 `json:"id"` // numero del registro
	At time.Time `json:"at"` // cuando ocurrio
	ActorName string `json:"actor_name"` // quien lo hizo
	ActorRole string `json:"actor_role"` // rol de quien lo hizo
	Action string `json:"action"` // tipo de accion
	SubmissionID string `json:"submission_id,omitempty"` // entrega relacionada
	StudentName string `json:"student_name,omitempty"` // estudiante de la entrega
	AssignmentTitle string `json:"assignment_title,omitempty"` // taller de la entrega
	Detail string `json:"detail,omitempty"` // detalle en texto
}

// pone un titulo entre comillas latinas
func quoted(title string) string { return "«" + title + "»" }

// agrega un registro a la bitacora, sin actor se registra como el sistema
func logAudit(q querier, actorID, action, groupID, submissionID, detail string) error {
	_, err := q.Exec(`INSERT INTO audit_log (at, actor_id, actor_name, actor_role, action, group_id, submission_id, detail)
		VALUES (?, NULLIF(?, ''),
			COALESCE((SELECT name FROM users WHERE id = ?), ?),
			COALESCE((SELECT role FROM users WHERE id = ?), ?),
			?, COALESCE(NULLIF(?, ''), (SELECT group_id FROM submissions WHERE id = ?)), NULLIF(?, ''), ?)`,
		fmtTime(time.Now()), actorID, actorID, SystemActorName, actorID, SystemActorRole,
		action, groupID, submissionID, submissionID, detail) // si no se da la clase se toma de la entrega
	return err
}

// columnas de un registro con estudiante y taller de la entrega
const auditSelect = `SELECT l.id, l.at, l.actor_name, l.actor_role, l.action, COALESCE(l.submission_id, ''),
		COALESCE(u.name, ''), COALESCE(a.title, ''), l.detail
	FROM audit_log l
	LEFT JOIN submissions s ON s.id = l.submission_id
	LEFT JOIN users u ON u.id = s.student_id
	LEFT JOIN assignments a ON a.id = s.assignment_id`

// lee los registros de una consulta
func scanAudit(rows *sql.Rows) ([]AuditEntry, error) {
	defer rows.Close()
	out := []AuditEntry{} // lista vacia en vez de nil
	for rows.Next() {
		var e AuditEntry
		var at string
		if err := rows.Scan(&e.ID, &at, &e.ActorName, &e.ActorRole, &e.Action, &e.SubmissionID, &e.StudentName, &e.AssignmentTitle, &e.Detail); err != nil {
			return nil, err
		}
		e.At = parseTime(at) // fecha
		out = append(out, e)
	}
	return out, rows.Err()
}

// bitacora de una clase del profesor, lo mas reciente primero
func (s *Store) GroupAudit(teacherID, groupID string, limit int) ([]AuditEntry, error) {
	if _, err := s.ownedGroup(s.db, teacherID, groupID); err != nil { // la clase debe ser del profesor
		return nil, err
	}
	if limit <= 0 || limit > 1000 { // limite fuera de rango
		limit = auditDefaultLimit
	}
	rows, err := s.db.Query(auditSelect+` WHERE l.group_id = ? ORDER BY l.id DESC LIMIT ?`, groupID, limit) // registros de la clase
	if err != nil {
		return nil, err
	}
	return scanAudit(rows)
}

// bitacora de una entrega oficial del profesor
func (s *Store) SubmissionAudit(teacherID, submissionID string) ([]AuditEntry, error) {
	if err := ownedOfficial(s.db, teacherID, submissionID); err != nil { // la entrega debe ser de una clase del profesor
		return nil, err
	}
	rows, err := s.db.Query(auditSelect+` WHERE l.submission_id = ? ORDER BY l.id DESC`, submissionID) // registros de la entrega
	if err != nil {
		return nil, err
	}
	return scanAudit(rows)
}
