package aiservice

import (
	"context"
	"errors"
	"time"
	"github.com/marlon/edu-trace/internal/ai"
	"github.com/marlon/edu-trace/internal/model"
)

// rutas y cabecera del servicio de IA
const (
	FeedbackPath = "/feedback" // retroalimentacion formal o informal
	HintPath = "/hint" // pista graduada
	ChatPath = "/chat" // chat con el tutor
	AnalysisPath = "/analysis" // analisis del proceso de un estudiante
	ReviewPath = "/review" // propuesta de revision con nota
	HealthPath = "/health" // revisa Ollama y devuelve modelo y version de prompts
	TokenHeader = "X-Internal-Token" // clave compartida con el core
	maxRequest = 8 << 20 // 8 MB por peticion, el analisis manda varias entregas
	maxLine = 4 << 20 // 4 MB por linea del stream, un reemplazo trae el texto completo
)

// codigos de error que el cliente traduce a los errores del paquete ai
const (
	codePromptTooLong = "prompt_too_long" // ai.ErrPromptTooLong
	codeIncomplete = "incomplete" // ai.ErrIncomplete
)

// tipos de evento del stream
const (
	eventToken = "token" // parte nueva del texto
	eventReplace = "replace" // texto completo corregido por EduTrace
	eventDone = "done" // termino bien
	eventError = "error" // fallo
)

// lo mismo que necesita el core de la IA, el servidor lo atiende con el cliente de Ollama
type Backend interface {
	StreamFeedback(ctx context.Context, fb model.FeedbackRequest, statement, rubric string, onToken func(string), onReplace func(string)) (ai.Checks, error) // retroalimentacion por partes
	StreamHint(ctx context.Context, req model.FeedbackRequest, statement string, onToken func(string)) error // pista por partes
	StreamChat(ctx context.Context, req model.ChatRequest, statement string, onToken func(string)) error // chat por partes
	StreamAnalysis(ctx context.Context, entries []ai.ProcessEntry, course string, onToken func(string)) error // analisis por partes
	SuggestReview(ctx context.Context, in ai.ReviewInput) (*ai.ReviewSuggestion, error) // propuesta de revision
	Model() string // nombre del modelo
	PromptVersion() string // version de los prompts
	Ping(ctx context.Context) error // revisa que Ollama responda
}

// cuerpo de pedir un feedback
type feedbackRequest struct {
	Request model.FeedbackRequest `json:"request"` // codigo, resultado y modalidad
	Statement string `json:"statement"` // enunciado del taller
	Rubric string `json:"rubric"` // criterios del taller
	Course string `json:"course"` // materia, en model va con json:"-" y hay que mandarla aparte
}

// cuerpo de pedir una pista
type hintRequest struct {
	Request model.FeedbackRequest `json:"request"` // codigo, nivel y pistas anteriores
	Statement string `json:"statement"` // enunciado del taller
	Course string `json:"course"` // materia
}

// cuerpo de pedir una conversacion tipo chat
type chatRequest struct {
	Request model.ChatRequest `json:"request"` // conversacion
	Statement string `json:"statement"` // enunciado del taller
	Course string `json:"course"` // materia
}

// cuerpo de  un analisis
type analysisRequest struct {
	Entries []ai.ProcessEntry `json:"entries"` // intentos y entregas del estudiante, sin nombre ni email
	Course string `json:"course"` // materia para elegir documentos
}

// respuesta de pedir una revision
type reviewReply struct {
	Suggestion *ai.ReviewSuggestion `json:"suggestion"` // propuesta de la IA
	SectionsFixed bool `json:"sections_fixed"` // en ai va con json
	Model string `json:"model"` // modelo que la genero
	Prompt string `json:"prompt"` // version de prompts que la genero
}

// respuesta de la salud del servicio y de los errores sin stream
type statusReply struct {
	Model string `json:"model,omitempty"` // nombre del modelo
	Prompt string `json:"prompt,omitempty"` // version de los prompts
	Error string `json:"error,omitempty"` // motivo del fallo
	Code string `json:"code,omitempty"` // codigo para errores conocidos
}

// un evento del stream
type event struct {
	Type string `json:"type"` // token, replace, done o error
	Text string `json:"text,omitempty"` // texto del token, del reemplazo o del error
	Code string `json:"code,omitempty"` // codigo para errores conocidos
	Checks *ai.Checks `json:"checks,omitempty"` // revisiones de la retroalimentacion al terminar
	Model string `json:"model,omitempty"` // modelo al terminar
	Prompt string `json:"prompt,omitempty"` // version de prompts al terminar
}

// codigo para un error conocido del paquete ai
func errorCode(err error) string {
	switch {
	case errors.Is(err, ai.ErrPromptTooLong): // el codigo no cabe en el contexto
		return codePromptTooLong
	case errors.Is(err, ai.ErrIncomplete): // el modelo alcanzo el limite de longitud
		return codeIncomplete
	}
	return ""
}

// error del paquete ai para un codigo, asi el core puede usar errors.Is igual que con Ollama local
func codeError(code, msg string) error {
	switch code {
	case codePromptTooLong:
		return ai.ErrPromptTooLong
	case codeIncomplete:
		return ai.ErrIncomplete
	}
	return errors.New(msg) // error sin codigo, se muestra el texto
}

// tiempo maximo del ping
const pingTimeout = 5 * time.Second