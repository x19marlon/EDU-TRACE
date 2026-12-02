package handler

import (
	"context"
	"github.com/marlon/edu-trace/internal/compiler"
	"github.com/marlon/edu-trace/internal/ai"
	"github.com/marlon/edu-trace/internal/model"
)

type Runner interface { // abstaccion de compilador y ejecutor de tests con cualquier objeto que tenga el metodo permitiendo probar el codigo de un estudiante sin tener que exponer el compilador y el ejecutor de tests
	CompileAndTest(ctx context.Context, code, stdin string, tests []model.TestCase) *model.CompileResult // compila, ejecuta y corre los casos de prueba
}

// abstaccion del servicio de AI 
type Assistant interface {
	StreamFeedback(ctx context.Context, fb model.FeedbackRequest, statement, rubric string, onToken func(string), onReplace func(string)) (ai.Checks, error) // retroalimentacion formal o informal por partes
	StreamHint(ctx context.Context, req model.FeedbackRequest, statement string, onToken func(string)) error // pista graduada por partes
	StreamChat(ctx context.Context, req model.ChatRequest, statement string, onToken func(string)) error // respuesta del chat por partes
	StreamAnalysis(ctx context.Context, entries []ai.ProcessEntry, course string, onToken func(string)) error // analisis del proceso de un estudiante para el profesor
	SuggestReview(ctx context.Context, in ai.ReviewInput) (*ai.ReviewSuggestion, error) // propuesta de revision con nota
	Model() string // nombre del modelo
	PromptVersion() string // version de los prompts
	Ping(ctx context.Context) error // revisa que la IA responda
}

var _ Runner = (*compiler.Compiler)(nil) // asegurando que compiler.Compiler implementa la interfaz Runner
var _ Assistant = (*ai.OllamaClient)(nil) // asegurando que ai.OllamaClient implementa la interfaz Assistant