package auth

import (
	"database/sql"
	"errors"
	"fmt"
	"math"
	"time"
)

const MaxLatePenalty = 5.0 // descuento maximo por dia de retraso

var ErrInvalidDeadline = errors.New("la configuración de la fecha límite no es válida") // politica de entrega invalida

// reglas de entrega de un taller
type AssignmentPolicy struct {
	AllowLate bool // acepta entregas tardias
	LateUntil *time.Time // cierre de las tardias
	LatePenalty *float64 // descuento por dia
	Evaluation bool // modo evaluacion
}

// revisa que las reglas tengan sentido con la fecha limite
func (p AssignmentPolicy) validate(dueAt *time.Time) error {
	if p.Evaluation && dueAt == nil { // la evaluacion necesita fecha limite
		return fmt.Errorf("%w: un taller en modo evaluación necesita fecha límite, porque la IA queda desactivada hasta esa fecha", ErrInvalidDeadline)
	}
	if p.LateUntil != nil && (dueAt == nil || !p.AllowLate || !p.LateUntil.After(*dueAt)) { // el cierre tardio debe ser despues de la fecha limite
		return fmt.Errorf("%w: el cierre de entregas tardías debe ser posterior a la fecha límite", ErrInvalidDeadline)
	}
	if p.LatePenalty != nil && (math.IsNaN(*p.LatePenalty) || *p.LatePenalty < 0 || *p.LatePenalty > MaxLatePenalty) { // descuento fuera de rango
		return fmt.Errorf("%w: la penalización por día debe estar entre 0.0 y 5.0", ErrInvalidDeadline)
	}
	if p.LatePenalty != nil && (dueAt == nil || !p.AllowLate) { // descuento sin fecha o sin tardias
		return fmt.Errorf("%w: la penalización solo aplica si el taller tiene fecha límite y acepta entregas tardías", ErrInvalidDeadline)
	}
	return nil
}

// error cuando la entrega llega despues del plazo
type DeadlineError struct {
	ClosedAt time.Time // cuando cerro
	Late bool // cerro el plazo de tardias
}

// mensaje segun el plazo que se vencio
func (e *DeadlineError) Error() string {
	if e.Late {
		return "el plazo para entregas tardías de este taller ya terminó"
	}
	return "la fecha límite de este taller ya pasó y no acepta entregas tardías"
}

// revisa si una entrega hecha en at esta dentro del plazo del taller
func checkDeadline(q querier, assignmentID, groupID string, at time.Time) error {
	var due, lateUntil sql.NullString // fechas que pueden ser NULL
	var allowLate bool // acepta tardias
	err := q.QueryRow(`SELECT due_at, allow_late, late_until FROM assignments WHERE id = ? AND group_id = ?`,
		assignmentID, groupID).Scan(&due, &allowLate, &lateUntil)
	if errors.Is(err, sql.ErrNoRows) { // el taller no es de esa clase
		return ErrNotFound
	}
	if err != nil || !due.Valid { // error o taller sin fecha limite
		return err
	}
	dueAt := parseTime(due.String) // fecha limite
	if !at.After(dueAt) { // a tiempo
		return nil
	}
	if !allowLate { // tarde y sin tardias
		return &DeadlineError{ClosedAt: dueAt}
	}
	if lateUntil.Valid { // hay cierre de tardias
		if until := parseTime(lateUntil.String); at.After(until) { // tambien paso el cierre
			return &DeadlineError{ClosedAt: until, Late: true}
		}
	}
	return nil // tarde pero aceptada
}
