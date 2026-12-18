package auth

import (
	"database/sql"
	"sort"
	"time"
)

// estimacion del tiempo de revision de un taller
type ReviewEstimate struct {
	AssignmentID string `json:"assignment_id"` // taller
	Title string `json:"title"` // titulo
	DueAt *time.Time `json:"due_at,omitempty"` // fecha limite
	Students int `json:"students"` // estudiantes que entregaron
	Returned int `json:"returned"` // ya devueltas
	Pending int `json:"pending"` // por revisar
	WithAI int `json:"with_ai"` // pendientes con estimacion de la IA
	NotCompiling int `json:"not_compiling"` // pendientes que no compilan
	FailingTests int `json:"failing_tests"` // pendientes con casos fallidos
	AllPassing int `json:"all_passing"` // pendientes que pasan todo
	TotalMinutes float64 `json:"total_minutes"` // minutos estimados en total
	PerSubmission float64 `json:"per_submission"` // minutos por entrega
}

// plan de revision de la clase
type ReviewPlan struct {
	Assignments []ReviewEstimate `json:"assignments"` // estimacion por taller
	Measured int `json:"measured"` // revisiones con tiempo medido
	MeasuredMinutes *float64 `json:"measured_minutes,omitempty"` // mediana del tiempo real
	EstimatedMinutes *float64 `json:"estimated_minutes,omitempty"` // mediana de lo que estimo la IA
}

// ultima entrega de un estudiante en un taller
type planRow struct {
	assignment string // taller
	success bool // compilo
	failed bool // fallo al ejecutar
	lines int // lineas de codigo
	testsTotal int // casos totales
	testsPassed int // casos pasados
	status string // estado de la revision
	aiMinutes sql.NullInt64 // minutos estimados por la IA
	reviewMs int64 // tiempo real de revision
}

// minutos estimados sin datos de la IA ni mediciones, segun como le fue al codigo
func fallbackMinutes(r planRow) float64 {
	minutes := 3.0 // codigo que funciona
	switch {
	case !r.success: // no compila
		minutes = 6
	case r.failed || r.testsPassed < r.testsTotal: // falla o no pasa casos
		minutes = 5
	}
	if r.lines > 60 { // codigo largo
		minutes += 2
	}
	return minutes
}

// mediana de una lista, nil si esta vacia
func median(values []float64) *float64 {
	if len(values) == 0 {
		return nil
	}
	sort.Float64s(values) // ordena
	m := values[len(values)/2] // valor del medio
	if len(values)%2 == 0 { // con cantidad par se promedian los dos del medio
		m = (values[len(values)/2-1] + values[len(values)/2]) / 2
	}
	return &m
}

// estima cuanto le falta al profesor para revisar cada taller de la clase
func (s *Store) ReviewPlan(teacherID, groupID string) (*ReviewPlan, error) {
	if _, err := s.ownedGroup(s.db, teacherID, groupID); err != nil { // la clase debe ser del profesor
		return nil, err
	}
	assignments, err := s.groupAssignments(groupID, false) // talleres de la clase
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(`SELECT s.student_id, s.assignment_id, s.success, s.run_error != '' OR s.exit_code != 0, s.lines,
			(SELECT COUNT(*) FROM submission_tests st WHERE st.submission_id = s.id),
			(SELECT COUNT(*) FILTER (WHERE st.passed) FROM submission_tests st WHERE st.submission_id = s.id),
			COALESCE(r.status, ''), r.ai_minutes, COALESCE(r.review_ms, 0)
		FROM submissions s LEFT JOIN reviews r ON r.submission_id = s.id
		WHERE s.group_id = ? AND s.kind = 'official' AND s.assignment_id IS NOT NULL
		ORDER BY s.created_at`, groupID)
	if err != nil {
		return nil, err
	}
	latest := map[[2]string]planRow{} // ultima entrega por estudiante y taller
	var measured, estimated []float64 // tiempos reales y estimados de revisiones devueltas
	for rows.Next() {
		var r planRow
		var student string
		if err := rows.Scan(&student, &r.assignment, &r.success, &r.failed, &r.lines, &r.testsTotal, &r.testsPassed,
			&r.status, &r.aiMinutes, &r.reviewMs); err != nil {
			rows.Close()
			return nil, err
		}
		latest[[2]string{student, r.assignment}] = r // en orden de fecha queda la ultima
		if r.status == ReviewReturned && r.reviewMs > 0 { // revision devuelta con tiempo medido
			measured = append(measured, float64(r.reviewMs)/60000)
			if r.aiMinutes.Valid { // la IA habia estimado
				estimated = append(estimated, float64(r.aiMinutes.Int64))
			}
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	plan := &ReviewPlan{Assignments: []ReviewEstimate{}, Measured: len(measured), MeasuredMinutes: median(measured), EstimatedMinutes: median(estimated)} // medianas

	byAssignment := map[string]*ReviewEstimate{} // estimacion por taller
	for _, a := range assignments {
		byAssignment[a.ID] = &ReviewEstimate{AssignmentID: a.ID, Title: a.Title, DueAt: a.DueAt}
	}
	for _, r := range latest { // suma cada entrega a su taller
		e, ok := byAssignment[r.assignment] // taller de la entrega
		if !ok { // taller borrado
			continue
		}
		e.Students++ // un estudiante mas
		if r.status == ReviewReturned { // ya devuelta
			e.Returned++
			continue
		}
		e.Pending++ // por revisar
		switch {
		case !r.success: // no compila
			e.NotCompiling++
		case r.testsTotal > 0 && r.testsPassed == r.testsTotal: // pasa todo
			e.AllPassing++
		case r.testsTotal > 0: // falla algun caso
			e.FailingTests++
		}
		if r.aiMinutes.Valid { // usa la estimacion de la IA
			e.WithAI++
			e.TotalMinutes += float64(r.aiMinutes.Int64)
		} else if plan.MeasuredMinutes != nil { // si no, la mediana real del profesor
			e.TotalMinutes += *plan.MeasuredMinutes
		} else { // si no hay nada, la estimacion fija
			e.TotalMinutes += fallbackMinutes(r)
		}
	}
	for _, a := range assignments { // arma la lista en el orden de los talleres
		e := byAssignment[a.ID]
		if e.Students == 0 { // sin entregas no se muestra
			continue
		}
		if e.Pending > 0 { // minutos por entrega pendiente
			e.PerSubmission = e.TotalMinutes / float64(e.Pending)
		}
		plan.Assignments = append(plan.Assignments, *e)
	}
	sort.SliceStable(plan.Assignments, func(i, j int) bool {
		a, b := plan.Assignments[i], plan.Assignments[j]
		if (a.Pending > 0) != (b.Pending > 0) { // primero los que tienen pendientes
			return a.Pending > 0
		}
		if a.DueAt != nil && b.DueAt != nil { // luego por fecha limite
			return a.DueAt.Before(*b.DueAt)
		}
		return a.DueAt != nil // los que tienen fecha antes que los que no
	})
	return plan, nil
}
