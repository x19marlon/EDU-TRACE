package auth

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"
)

// tipos de marca sobre el codigo y limites
const (
	AnnotationHighlight = "highlight" // resaltar lineas
	AnnotationStrike = "strike" // tachar lineas
	AnnotationGood = "good" // marcar lineas bien hechas
	AnnotationNote = "note" // nota general
	AnnotationDrawing = "drawing" // dibujo a mano sobre el codigo

	maxAnnotationComment = 2000 // caracteres maximos del comentario
	maxDrawingStrokes = 100 // trazos maximos de un dibujo
	maxStrokePoints = 2000 // puntos maximos de un trazo
	maxDrawingColumns = 400 // ancho maximo del dibujo en columnas
)

var (
	ErrInvalidAnnotation = errors.New("anotación inválida") // datos de la marca no validos
	penColors = map[string]bool{"#D64545": true, "#7154CC": true, "#3A8F6F": true} // colores permitidos para dibujar
)

// marca de un profesor o monitor sobre una entrega
type Annotation struct {
	ID string `json:"id"` // identificador
	SubmissionID string `json:"submission_id"` // entrega marcada
	AuthorID string `json:"author_id"` // quien la hizo
	AuthorName string `json:"author_name"` // nombre del autor
	AuthorRole Role `json:"author_role"` // rol del autor
	Kind string `json:"kind"` // tipo de marca
	LineStart int `json:"line_start,omitempty"` // primera linea marcada
	LineEnd int `json:"line_end,omitempty"` // ultima linea marcada
	Comment string `json:"comment,omitempty"` // comentario opcional
	Data json.RawMessage `json:"data,omitempty"` // trazos del dibujo
	SentAt *time.Time `json:"sent_at,omitempty"` // cuando el monitor la envio al estudiante
	CreatedAt time.Time `json:"created_at"` // fecha de creacion
}

// datos que llegan del navegador para crear una marca
type AnnotationInput struct {
	Kind string `json:"kind"`
	LineStart int `json:"line_start"`
	LineEnd int `json:"line_end"`
	Comment string `json:"comment"`
	Data json.RawMessage `json:"data"`
}

// dibujo con sus trazos
type drawing struct {
	Strokes []stroke `json:"strokes"`
}

// un trazo del dibujo
type stroke struct {
	Color string `json:"color"` // color del lapiz
	Width float64 `json:"width"` // grosor
	Points [][2]float64 `json:"points"` // puntos columna y linea
}

// valida un dibujo y lo vuelve a codificar quitando campos extra
func normalizeDrawing(raw json.RawMessage, lines int) (json.RawMessage, error) {
	var d drawing
	if err := json.Unmarshal(raw, &d); err != nil || len(d.Strokes) == 0 || len(d.Strokes) > maxDrawingStrokes { // json invalido, vacio o con demasiados trazos
		return nil, ErrInvalidAnnotation
	}
	for i, s := range d.Strokes {
		if !penColors[s.Color] || s.Width < 1 || s.Width > 8 || len(s.Points) == 0 || len(s.Points) > maxStrokePoints { // color, grosor o puntos fuera de rango
			return nil, ErrInvalidAnnotation
		}
		for _, p := range s.Points {
			if p[0] < -2 || p[0] > maxDrawingColumns || p[1] < -1 || p[1] > float64(lines)+1 { // punto fuera del codigo
				return nil, ErrInvalidAnnotation
			}
		}
		d.Strokes[i] = s
	}
	return json.Marshal(d) // solo los campos conocidos
}

// revisa que el usuario pueda marcar la entrega y devuelve cuantas lineas tiene
func (s *Store) annotationTarget(u *User, submissionID string) (int, error) {
	var lines int
	var err error
	switch u.Role {
	case RoleTeacher: // profesor de la materia
		err = s.db.QueryRow(`SELECT s.lines FROM submissions s
			JOIN class_groups g ON g.id = s.group_id
			JOIN courses c ON c.id = g.course_id
			WHERE s.id = ? AND c.id IN (SELECT course_id FROM course_staff WHERE teacher_id = ?)`, submissionID, u.ID).Scan(&lines)
	case RoleMonitor: // monitor de la clase, solo entregas oficiales
		err = s.db.QueryRow(`SELECT s.lines FROM submissions s
			JOIN group_monitors gm ON gm.group_id = s.group_id
			WHERE s.id = ? AND gm.monitor_id = ? AND s.kind = 'official'`, submissionID, u.ID).Scan(&lines)
	default: // los estudiantes no marcan
		return 0, ErrNotFound
	}
	if errors.Is(err, sql.ErrNoRows) { // no tiene acceso
		return 0, ErrNotFound
	}
	return lines, err
}

// crea una marca sobre una entrega
func (s *Store) AddAnnotation(u *User, submissionID string, in AnnotationInput) (*Annotation, error) {
	lines, err := s.annotationTarget(u, submissionID) // permiso y numero de lineas
	if err != nil {
		return nil, err
	}
	a := &Annotation{
		SubmissionID: submissionID, AuthorID: u.ID, AuthorName: u.Name, AuthorRole: u.Role,
		Kind: in.Kind, Comment: strings.TrimSpace(in.Comment), CreatedAt: time.Now().UTC(),
	}
	if utf8.RuneCountInString(a.Comment) > maxAnnotationComment { // comentario demasiado largo
		return nil, ErrInvalidAnnotation
	}
	switch in.Kind { // validacion segun el tipo
	case AnnotationHighlight, AnnotationStrike, AnnotationGood: // necesitan un rango de lineas valido
		if in.LineStart < 1 || in.LineEnd < in.LineStart || in.LineEnd > lines {
			return nil, ErrInvalidAnnotation
		}
		a.LineStart, a.LineEnd = in.LineStart, in.LineEnd
	case AnnotationNote: // la nota necesita texto
		if a.Comment == "" {
			return nil, ErrInvalidAnnotation
		}
	case AnnotationDrawing: // el dibujo se valida aparte
		if a.Data, err = normalizeDrawing(in.Data, lines); err != nil {
			return nil, err
		}
	default: // tipo desconocido
		return nil, ErrInvalidAnnotation
	}
	if a.ID, err = randomHex(12); err != nil { // identificador nuevo
		return nil, err
	}
	var lineStart, lineEnd any // NULL si la marca no usa lineas
	if a.LineStart > 0 {
		lineStart, lineEnd = a.LineStart, a.LineEnd
	}
	if _, err := s.db.Exec(`INSERT INTO code_annotations (id, submission_id, author_id, kind, line_start, line_end, comment, data, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.ID, a.SubmissionID, a.AuthorID, a.Kind, lineStart, lineEnd, a.Comment, string(a.Data), fmtTime(a.CreatedAt)); err != nil {
		return nil, err
	}
	return a, nil // marca creada
}

// marcas de monitores ya enviadas al dueño de la entrega
const sentToOwner = `a.submission_id = ? AND u.role = 'monitor' AND a.sent_at IS NOT NULL
	AND EXISTS (SELECT 1 FROM submissions s WHERE s.id = a.submission_id AND s.student_id = ?)`

// columnas de una marca con el nombre del autor
const annotationSelect = `SELECT a.id, a.submission_id, a.author_id, u.name, u.role, a.kind,
		COALESCE(a.line_start, 0), COALESCE(a.line_end, 0), a.comment, a.data, a.sent_at, a.created_at
	FROM code_annotations a JOIN users u ON u.id = a.author_id`

// lista las marcas con la condicion dada en orden de creacion
func (s *Store) queryAnnotations(where string, args ...any) ([]Annotation, error) {
	rows, err := s.db.Query(annotationSelect+` WHERE `+where+` ORDER BY a.created_at`, args...) // arma la consulta con la condicion
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Annotation{} // lista vacia en vez de nil
	for rows.Next() {
		var a Annotation
		var data string
		var sent sql.NullString
		var created string
		if err := rows.Scan(&a.ID, &a.SubmissionID, &a.AuthorID, &a.AuthorName, &a.AuthorRole, &a.Kind,
			&a.LineStart, &a.LineEnd, &a.Comment, &data, &sent, &created); err != nil {
			return nil, err
		}
		if data != "" { // solo los dibujos tienen datos
			a.Data = json.RawMessage(data)
		}
		a.SentAt, a.CreatedAt = timePtr(sent), parseTime(created) // fechas
		out = append(out, a)
	}
	return out, rows.Err()
}

// marcas que puede ver el usuario en una entrega, segun su rol
func (s *Store) AnnotationsFor(u *User, submissionID string) []Annotation {
	var list []Annotation
	var err error
	switch u.Role {
	case RoleTeacher: // el profesor ve todas
		if _, err = s.annotationTarget(u, submissionID); err == nil {
			list, err = s.queryAnnotations(`a.submission_id = ?`, submissionID)
		}
	case RoleMonitor: // el monitor ve las suyas y las enviadas, o si es el dueño solo las enviadas
		if _, err = s.annotationTarget(u, submissionID); errors.Is(err, ErrNotFound) { // no es monitor de esa clase, puede ser su propia entrega
			list, err = s.queryAnnotations(sentToOwner, submissionID, u.ID)
		} else if err == nil { // es monitor de la clase
			list, err = s.queryAnnotations(`a.submission_id = ? AND (a.author_id = ? OR (u.role = 'monitor' AND a.sent_at IS NOT NULL))`, submissionID, u.ID)
		}
	case RoleStudent: // el estudiante solo ve las que le enviaron
		list, err = s.queryAnnotations(sentToOwner, submissionID, u.ID)
	}
	if err != nil {
		if !errors.Is(err, ErrNotFound) { // solo se registran errores reales
			slog.Error("cargar anotaciones", "submission_id", submissionID, "error", err)
		}
		return []Annotation{} // ante error se muestra la lista vacia
	}
	if list == nil { // nunca nil para que el json sea []
		return []Annotation{}
	}
	return list
}

// borra una marca, el profesor cualquiera de su materia y el monitor solo las suyas
func (s *Store) DeleteAnnotation(u *User, annotationID string) error {
	switch u.Role {
	case RoleTeacher: // cualquier marca de entregas de sus materias
		return affected(s.db.Exec(`DELETE FROM code_annotations WHERE id = ? AND submission_id IN (
			SELECT s.id FROM submissions s
			JOIN class_groups g ON g.id = s.group_id
			JOIN courses c ON c.id = g.course_id
			WHERE c.id IN (SELECT course_id FROM course_staff WHERE teacher_id = ?))`, annotationID, u.ID))
	case RoleMonitor: // solo las propias
		return affected(s.db.Exec(`DELETE FROM code_annotations WHERE id = ? AND author_id = ?`, annotationID, u.ID))
	}
	return ErrNotFound
}

// el monitor envia al estudiante sus marcas pendientes y se le avisa
func (s *Store) SendMonitorAnnotations(monitor *User, submissionID string) (int64, time.Time, error) {
	now := time.Now().UTC()
	if monitor.Role != RoleMonitor { // solo monitores
		return 0, now, ErrNotFound
	}
	if _, err := s.annotationTarget(monitor, submissionID); err != nil { // debe ser monitor de esa clase
		return 0, now, err
	}
	res, err := s.db.Exec(`UPDATE code_annotations SET sent_at = ?
		WHERE submission_id = ? AND author_id = ? AND sent_at IS NULL`, fmtTime(now), submissionID, monitor.ID) // marca como enviadas las pendientes
	if err != nil {
		return 0, now, err
	}
	n, err := res.RowsAffected() // cuantas se enviaron
	if err != nil || n == 0 { // nada que enviar
		return n, now, err
	}
	detail := "Envió 1 marca al estudiante" // texto para la bitacora
	if n > 1 { // plural
		detail = fmt.Sprintf("Envió %d marcas al estudiante", n)
	}
	if err := logAudit(s.db, monitor.ID, AuditAnnotationsSent, "", submissionID, detail); err != nil { // registra el envio
		return n, now, err
	}
	return n, now, notifyStudent(s.db, submissionID, NoticeAnnotations, "Un monitor marcó el código de") // avisa al estudiante
}
