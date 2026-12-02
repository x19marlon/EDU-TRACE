package handler

import (
	"encoding/csv"
	"fmt"
	"mime"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/marlon/edu-trace/internal/auth"
)

var fileSafe = regexp.MustCompile(`[^\p{L}\p{N}]+`) // todo lo que no sea letra o numero

// protege una celda contra inyeccion de formulas en Excel
func csvCell(s string) string {
	if s == "" { // vacia
		return s
	}
	if _, err := strconv.ParseFloat(s, 64); err == nil { // los numeros, incluso negativos, se dejan
		return s
	}
	if strings.ContainsRune("=+-@\t\r", rune(s[0])) { // empieza como formula
		return "'" + s // el apostrofo hace que Excel lo trate como texto
	}
	return s
}

// nota como texto, vacia si no hay
func gradeCell(g *float64) string {
	if g == nil {
		return ""
	}
	return strconv.FormatFloat(*g, 'f', -1, 64)
}

// fecha en hora local, vacia si no hay
func timeCell(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.In(time.Local).Format("2006-01-02 15:04")
}

// responde un archivo CSV descargable
func writeCSV(w http.ResponseWriter, name string, rows [][]string) {
	filename := strings.Trim(fileSafe.ReplaceAllString(strings.ToLower(name), "-"), "-") + ".csv" // nombre de archivo seguro
	w.Header().Set("Content-Type", "text/csv; charset=utf-8") // tipo CSV
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename})) // el navegador lo descarga
	w.Header().Set("Cache-Control", "no-store")
	w.Write([]byte("\xEF\xBB\xBF")) // marca BOM para que Excel lea bien las tildes
	cw := csv.NewWriter(w)
	cw.UseCRLF = true // saltos de linea de Windows
	for _, row := range rows {
		for i := range row {
			row[i] = csvCell(row[i]) // protege cada celda
		}
		cw.Write(row)
	}
	cw.Flush() // termina de escribir
}

// GET de la planilla de notas de la clase en CSV
func (h *ClassesHandler) ExportGrades(w http.ResponseWriter, r *http.Request) {
	sheet, err := h.store.GradeSheet(auth.UserFrom(r.Context()).ID, r.PathValue("id")) // notas por estudiante y taller
	if err != nil {
		writeStoreErr(w, err, "exportar las notas")
		return
	}
	header := []string{"Nombre", "Dirección de correo"} // encabezado
	for _, a := range sheet.Assignments { // una columna por taller
		header = append(header, a.Title)
	}
	rows := [][]string{append(header, "Promedio")} // ultima columna el promedio
	for _, row := range sheet.Rows { // una fila por estudiante
		line := []string{row.Name, row.Email}
		for _, a := range sheet.Assignments {
			line = append(line, gradeCell(row.Grades[a.ID]))
		}
		rows = append(rows, append(line, gradeCell(row.Average)))
	}
	writeCSV(w, "notas "+sheet.CourseName+" "+sheet.GroupName, rows) // envia el archivo
}

var originLabel = map[string]string{auth.OriginAI: "IA aprobada sin cambios", auth.OriginAIEdited: "IA editada por el profesor", auth.OriginTeacher: "Profesor"} // texto de cada origen

// GET de las revisiones devueltas de la clase en CSV
func (h *ClassesHandler) ExportReviews(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFrom(r.Context())
	group, err := h.store.GroupForTeacher(user.ID, r.PathValue("id")) // clase del profesor
	if err != nil {
		writeStoreErr(w, err, "exportar las revisiones")
		return
	}
	list, err := h.store.ReviewsExport(user.ID, group.ID) // revisiones devueltas
	if err != nil {
		writeStoreErr(w, err, "exportar las revisiones")
		return
	}
	rows := [][]string{{"Nombre", "Dirección de correo", "Taller", "Entregada", "Retraso (horas)", "Casos que pasa", "Nota",
		"Nota propuesta por la IA", "Devuelta", "Origen del texto", "Modelo de IA", "Minutos de revisión", "Retroalimentación"}}
	for _, e := range list { // una fila por revision
		late, tests := "", ""
		if e.LateSeconds > 0 { // retraso en horas
			late = strconv.FormatFloat(float64(e.LateSeconds)/3600, 'f', 1, 64)
		}
		if e.TestsTotal > 0 { // casos que paso sobre el total
			tests = fmt.Sprintf("%d/%d", e.TestsPassed, e.TestsTotal)
		}
		submitted := e.SubmittedAt
		rows = append(rows, []string{e.StudentName, e.Email, e.Assignment, timeCell(&submitted), late, tests, gradeCell(e.Grade),
			gradeCell(e.AIGrade), timeCell(e.ReturnedAt), originLabel[e.Origin], e.AIModel, strconv.FormatFloat(float64(e.ReviewMs)/60000, 'f', 1, 64), e.Feedback})
	}
	writeCSV(w, "revisiones "+group.CourseName+" "+group.Name, rows) // envia el archivo
}
