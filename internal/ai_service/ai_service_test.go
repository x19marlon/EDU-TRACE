package aiservice

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"github.com/marlon/edu-trace/internal/ai"
	"github.com/marlon/edu-trace/internal/model"
)

// backend falso que responde sin Ollama y guarda lo que recibio
type fakeBackend struct {
	err error // error que devuelven todas las llamadas
	pingErr error // error del ping
	gotCourse string // materia que llego
	gotEntries int // entregas que llegaron al analisis
	block chan struct{} // si no es nil el chat espera hasta que se cancele
	canceled chan struct{} // se cierra cuando el contexto del servidor se cancela
}

func (f *fakeBackend) StreamFeedback(ctx context.Context, fb model.FeedbackRequest, statement, rubric string, onToken func(string), onReplace func(string)) (ai.Checks, error) {
	f.gotCourse = fb.Course
	onToken("Hola ")
	onToken(statement + "|" + rubric)
	onReplace("texto corregido\ncon dos lineas")
	return ai.Checks{SectionsOK: true, QualityOK: false}, f.err
}

func (f *fakeBackend) StreamHint(ctx context.Context, req model.FeedbackRequest, statement string, onToken func(string)) error {
	f.gotCourse = req.Course
	if f.err != nil {
		return f.err
	}
	onToken("pista")
	return nil
}

func (f *fakeBackend) StreamChat(ctx context.Context, req model.ChatRequest, statement string, onToken func(string)) error {
	f.gotCourse = req.Course
	onToken("primera parte ")
	if f.block != nil { // simula una respuesta larga que el usuario abandona
		select {
		case <-ctx.Done():
			close(f.canceled)
			return ctx.Err()
		case <-f.block:
		}
	}
	return f.err
}

func (f *fakeBackend) StreamAnalysis(ctx context.Context, entries []ai.ProcessEntry, course string, onToken func(string)) error {
	f.gotCourse, f.gotEntries = course, len(entries)
	onToken("análisis")
	return f.err
}

func (f *fakeBackend) SuggestReview(ctx context.Context, in ai.ReviewInput) (*ai.ReviewSuggestion, error) {
	f.gotCourse = in.Course
	if f.err != nil {
		return nil, f.err
	}
	return &ai.ReviewSuggestion{Feedback: "bien", Grade: 4.2, Confidence: "alta", Levels: map[string]string{"rae_1": "logrado"}, Minutes: 5, SectionsFixed: true}, nil
}

func (f *fakeBackend) Model() string { return "modelo-prueba" }

func (f *fakeBackend) PromptVersion() string { return "abcd1234" }

func (f *fakeBackend) Ping(ctx context.Context) error { return f.pingErr }

// levanta el servicio con el backend falso y devuelve un cliente con la clave correcta
func setup(t *testing.T, f *fakeBackend) *Client {
	t.Helper()
	ts := httptest.NewServer(NewHandler(f, "clave"))
	t.Cleanup(ts.Close)
	return NewClient(ts.URL, "clave")
}

func TestFeedbackStream(t *testing.T) {
	f := &fakeBackend{}
	c := setup(t, f)
	var tokens []string
	var replaced string
	checks, err := c.StreamFeedback(context.Background(), model.FeedbackRequest{Code: "int main(){}", Course: "Programación I"}, "enunciado", "rubrica",
		func(s string) { tokens = append(tokens, s) }, func(s string) { replaced = s })
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(tokens, "") != "Hola enunciado|rubrica" || replaced != "texto corregido\ncon dos lineas" {
		t.Fatalf("tokens %q, reemplazo %q", tokens, replaced)
	}
	if !checks.SectionsOK || checks.QualityOK {
		t.Fatalf("revisiones: %+v", checks)
	}
	if f.gotCourse != "Programación I" {
		t.Fatalf("la materia no llegó al servicio: %q", f.gotCourse)
	}
	if c.Model() != "modelo-prueba" || c.PromptVersion() != "abcd1234" {
		t.Fatalf("modelo %q, prompts %q", c.Model(), c.PromptVersion())
	}
}

func TestOtherStreams(t *testing.T) {
	f := &fakeBackend{}
	c := setup(t, f)
	var out strings.Builder
	if err := c.StreamHint(context.Background(), model.FeedbackRequest{Course: "Programación II"}, "", func(s string) { out.WriteString(s) }); err != nil || out.String() != "pista" || f.gotCourse != "Programación II" {
		t.Fatalf("pista: %v %q %q", err, out.String(), f.gotCourse)
	}
	out.Reset()
	if err := c.StreamChat(context.Background(), model.ChatRequest{Course: "Programación III"}, "", func(s string) { out.WriteString(s) }); err != nil || out.String() != "primera parte " || f.gotCourse != "Programación III" {
		t.Fatalf("chat: %v %q %q", err, out.String(), f.gotCourse)
	}
	out.Reset()
	entries := []ai.ProcessEntry{{When: time.Now(), Code: "a"}, {When: time.Now(), Code: "b", Official: true}}
	if err := c.StreamAnalysis(context.Background(), entries, "Programación I", func(s string) { out.WriteString(s) }); err != nil || out.String() != "análisis" || f.gotEntries != 2 {
		t.Fatalf("análisis: %v %q %d", err, out.String(), f.gotEntries)
	}
}

func TestKnownErrorsKeepTheirIdentity(t *testing.T) {
	c := setup(t, &fakeBackend{err: ai.ErrPromptTooLong})
	if err := c.StreamHint(context.Background(), model.FeedbackRequest{}, "", func(string) {}); !errors.Is(err, ai.ErrPromptTooLong) {
		t.Fatalf("en el stream debe seguir siendo ai.ErrPromptTooLong: %v", err)
	}
	if _, err := c.SuggestReview(context.Background(), ai.ReviewInput{}); !errors.Is(err, ai.ErrPromptTooLong) {
		t.Fatalf("en /review debe seguir siendo ai.ErrPromptTooLong (la cola no lo reintenta): %v", err)
	}
	c = setup(t, &fakeBackend{err: errors.New("Ollama devolvió 500")})
	if err := c.StreamChat(context.Background(), model.ChatRequest{}, "", func(string) {}); err == nil || err.Error() != "Ollama devolvió 500" {
		t.Fatalf("un error sin código conserva su texto: %v", err)
	}
}

func TestReview(t *testing.T) {
	f := &fakeBackend{}
	c := setup(t, f)
	sug, err := c.SuggestReview(context.Background(), ai.ReviewInput{Code: "x", Course: "Programación I"})
	if err != nil {
		t.Fatal(err)
	}
	if sug.Grade != 4.2 || sug.Levels["rae_1"] != "logrado" || !sug.SectionsFixed || sug.Minutes != 5 || f.gotCourse != "Programación I" {
		t.Fatalf("propuesta: %+v, materia %q", sug, f.gotCourse)
	}
}

func TestUnavailable(t *testing.T) {
	c := setup(t, &fakeBackend{})
	bad := NewClient(c.base, "otra") // clave equivocada
	if err := bad.StreamChat(context.Background(), model.ChatRequest{}, "", func(string) {}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("con clave equivocada: %v", err)
	}
	if bad.Ping(context.Background()) == nil {
		t.Fatal("ping con clave equivocada debe fallar")
	}
	down := NewClient("http://127.0.0.1:1", "clave") // nadie escucha
	if _, err := down.SuggestReview(context.Background(), ai.ReviewInput{}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("servicio caído: %v", err)
	}
	c = setup(t, &fakeBackend{pingErr: errors.New("cannot reach Ollama")})
	if err := c.Ping(context.Background()); err == nil || !strings.Contains(err.Error(), "Ollama") {
		t.Fatalf("Ollama caído: %v", err)
	}
	if c.Model() != "modelo-prueba" {
		t.Fatal("aunque Ollama esté caído el servicio informa el modelo")
	}
}

func TestCancelReachesOllama(t *testing.T) {
	f := &fakeBackend{block: make(chan struct{}), canceled: make(chan struct{})}
	c := setup(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	got := make(chan string, 1)
	done := make(chan error, 1)
	go func() {
		done <- c.StreamChat(ctx, model.ChatRequest{}, "", func(s string) { got <- s })
	}()
	<-got // el primer token llego, el estudiante cierra la pestaña
	cancel()
	select {
	case <-f.canceled: // el contexto del servicio se cancelo, Ollama deja de generar
	case <-time.After(5 * time.Second):
		t.Fatal("la cancelación del core no llegó al servicio")
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("el cliente debe devolver context.Canceled: %v", err)
	}
}