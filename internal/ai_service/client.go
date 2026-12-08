package aiservice

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"github.com/marlon/edu-trace/internal/ai"
	"github.com/marlon/edu-trace/internal/model"
)

// mensaje cuando el servicio no responde, el detalle va al log
var ErrUnavailable = errors.New("el servicio de IA no está disponible, intenta de nuevo en un momento")

// cliente HTTP que cumple la interfaz Assistant de handler
type Client struct {
	base string // direccion del servicio
	token string // clave compartida
	http *http.Client // sin tiempo maximo propio, lo pone el contexto de cada peticion
	mu sync.Mutex // protege model y prompt
	model string // ultimo modelo que informo el servicio
	prompt string // ultima version de prompts que informo el servicio
}

// crea el cliente, el tiempo maximo lo pone el contexto porque las respuestas pueden tardar minutos
func NewClient(baseURL, token string) *Client {
	return &Client{base: baseURL, token: token, http: &http.Client{}}
}

// retroalimentacion formal o informal por partes
func (c *Client) StreamFeedback(ctx context.Context, fb model.FeedbackRequest, statement, rubric string, onToken func(string), onReplace func(string)) (ai.Checks, error) {
	checks, err := c.stream(ctx, FeedbackPath, feedbackRequest{Request: fb, Statement: statement, Rubric: rubric, Course: fb.Course}, onToken, onReplace)
	if checks == nil { // error o respuesta sin revisiones
		return ai.Checks{}, err
	}
	return *checks, err
}

// pista graduada por partes
func (c *Client) StreamHint(ctx context.Context, req model.FeedbackRequest, statement string, onToken func(string)) error {
	_, err := c.stream(ctx, HintPath, hintRequest{Request: req, Statement: statement, Course: req.Course}, onToken, nil)
	return err
}

// respuesta del chat por partes
func (c *Client) StreamChat(ctx context.Context, req model.ChatRequest, statement string, onToken func(string)) error {
	_, err := c.stream(ctx, ChatPath, chatRequest{Request: req, Statement: statement, Course: req.Course}, onToken, nil)
	return err
}

// analisis del proceso de un estudiante por partes
func (c *Client) StreamAnalysis(ctx context.Context, entries []ai.ProcessEntry, course string, onToken func(string)) error {
	_, err := c.stream(ctx, AnalysisPath, analysisRequest{Entries: entries, Course: course}, onToken, nil)
	return err
}

// propuesta de revision con nota
func (c *Client) SuggestReview(ctx context.Context, in ai.ReviewInput) (*ai.ReviewSuggestion, error) {
	resp, err := c.post(ctx, ReviewPath, in)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK { // la IA fallo o la peticion no era valida
		return nil, c.replyError(resp)
	}
	var reply reviewReply
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxLine)).Decode(&reply); err != nil || reply.Suggestion == nil {
		return nil, unavailable(fmt.Errorf("respuesta de /review inválida: %v", err))
	}
	reply.Suggestion.SectionsFixed = reply.SectionsFixed // viaja aparte porque en ai va con json:"-"
	c.remember(reply.Model, reply.Prompt)
	return reply.Suggestion, nil
}

// nombre del modelo, si aun no lo sabe lo pregunta al servicio
func (c *Client) Model() string {
	c.mu.Lock()
	m := c.model
	c.mu.Unlock()
	if m == "" { // el servicio no respondia al arrancar
		c.refresh()
		c.mu.Lock()
		m = c.model
		c.mu.Unlock()
	}
	return m
}

// version de los prompts, si aun no la sabe la pregunta al servicio
func (c *Client) PromptVersion() string {
	c.mu.Lock()
	p := c.prompt
	c.mu.Unlock()
	if p == "" {
		c.refresh()
		c.mu.Lock()
		p = c.prompt
		c.mu.Unlock()
	}
	return p
}

// revisa que el servicio y Ollama respondan, y de paso guarda modelo y version de prompts
func (c *Client) Ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, pingTimeout) // el health no debe quedarse esperando
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+HealthPath, nil)
	if err != nil {
		return err
	}
	req.Header.Set(TokenHeader, c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var reply statusReply
	json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&reply) // en 401 no trae JSON y queda vacio
	c.remember(reply.Model, reply.Prompt) // el servicio informa el modelo aunque Ollama este caido
	if resp.StatusCode != http.StatusOK {
		if reply.Error != "" {
			return errors.New(reply.Error)
		}
		return fmt.Errorf("servicio de IA responde %d", resp.StatusCode)
	}
	return nil
}

// pide modelo y version de prompts sin importar si Ollama responde
func (c *Client) refresh() {
	if err := c.Ping(context.Background()); err != nil {
		slog.Warn("servicio de IA sin responder al pedir el modelo", "error", err)
	}
}

// guarda modelo y version de prompts si vienen
func (c *Client) remember(model, prompt string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if model != "" {
		c.model = model
	}
	if prompt != "" {
		c.prompt = prompt
	}
}

// manda una peticion JSON con la clave, si no hay conexion devuelve ErrUnavailable
func (c *Client) post(ctx context.Context, path string, body any) (*http.Response, error) {
	data, err := json.Marshal(body) // peticion a JSON
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(data)) // se cancela si el usuario se va
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(TokenHeader, c.token) // el servicio solo atiende al core
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil { // el usuario cancelo o se acabo el tiempo, se devuelve tal cual
			return nil, ctx.Err()
		}
		return nil, unavailable(err)
	}
	return resp, nil
}

// lee el stream NDJSON y llama a onToken y onReplace, devuelve las revisiones del evento done
func (c *Client) stream(ctx context.Context, path string, body any, onToken, onReplace func(string)) (*ai.Checks, error) {
	resp, err := c.post(ctx, path, body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK { // fallo antes de empezar el stream
		return nil, c.replyError(resp)
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), maxLine) // un reemplazo puede traer el texto completo
	for sc.Scan() { // una linea por evento
		var ev event
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			return nil, unavailable(fmt.Errorf("evento inválido: %w", err))
		}
		switch ev.Type {
		case eventToken: // parte nueva
			if onToken != nil {
				onToken(ev.Text)
			}
		case eventReplace: // texto corregido por EduTrace
			if onReplace != nil {
				onReplace(ev.Text)
			}
		case eventDone: // termino bien
			c.remember(ev.Model, ev.Prompt)
			return ev.Checks, nil
		case eventError: // fallo la IA
			return nil, codeError(ev.Code, ev.Text)
		}
	}
	if ctx.Err() != nil { // el usuario cancelo
		return nil, ctx.Err()
	}
	return nil, unavailable(fmt.Errorf("el stream de %s se cortó: %v", path, sc.Err())) // se cayo el servicio a mitad de respuesta
}

// error de una respuesta que no es 200
func (c *Client) replyError(resp *http.Response) error {
	var reply statusReply
	if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&reply) != nil || reply.Error == "" { // 401 u otra respuesta sin JSON
		return unavailable(fmt.Errorf("servicio de IA responde %d", resp.StatusCode))
	}
	if resp.StatusCode == http.StatusBadGateway { // la IA fallo, el texto sirve para el usuario
		return codeError(reply.Code, reply.Error)
	}
	return unavailable(errors.New(reply.Error)) // peticion invalida u otro error interno
}

// registra el detalle y devuelve el mensaje para el usuario
func unavailable(err error) error {
	slog.Error("servicio de IA no disponible", "error", err)
	return ErrUnavailable
}