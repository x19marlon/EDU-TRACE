package auth

import (
	"database/sql"
	"errors"
)

// limites del historial del estudiante
const (
	historySubmissionsLimit = 1000 // entregas oficiales maximas
	historyAttemptsLimit = 500 // intentos maximos
)

// historial completo del estudiante
type StudentHistory struct {
	Submissions []StudentSubmission `json:"submissions"` // entregas oficiales
	Attempts []StudentSubmission `json:"attempts"` // intentos de compilacion
}

// entregas e intentos del estudiante en todas sus clases
func (s *Store) History(studentID string) (*StudentHistory, error) {
	subs, err := s.studentSubmissions(studentID, KindOfficial, historySubmissionsLimit) // entregas oficiales
	if err != nil {
		return nil, err
	}
	attempts, err := s.studentSubmissions(studentID, KindAttempt, historyAttemptsLimit) // intentos
	if err != nil {
		return nil, err
	}
	return &StudentHistory{Submissions: subs, Attempts: attempts}, nil
}

// una entrega completa del propio estudiante
func (s *Store) OwnSubmission(studentID, submissionID string) (*Submission, error) {
	sub, err := scanSubmission(s.db.QueryRow(`SELECT `+metaCols+`, `+contentCols+`
		FROM submissions s WHERE s.id = ? AND s.student_id = ?`, submissionID, studentID)) // solo si es suya
	if errors.Is(err, sql.ErrNoRows) { // no existe o no es suya
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return sub, s.withTests(sub, false) // con los casos de prueba sin datos de los ocultos
}
