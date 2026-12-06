package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"
	"github.com/marlon/edu-trace/internal/model"
) 

// rutas y cabecera del sandbox
const (
	RunPath = "/run" // compilar y correr
	HealthPath = "/health" // estado del sandbox
	TokenHeader = "X-Internal-Token" // cabecera con el token secreto compartido con el core 
	MaxRequest = 1 << 20 // 1 MB de request para el sandbox
	maxResponse = 4 << 20 // 4 MB de respuesta como maximo del sandbox
)

// lo que manda el core para compilar
type RunRequest struct {
	Code string `json:"code"` // codigo del estudiante
	Stdin string `json:"stdin"` // entrada del programa
	Tests []model.TestCase `json:"tests,omitempty"` // casos de prueba, incluidos los ocultos
}

// cliente HTTP que cumple la interfaz Runner de handler
type Client struct {
	base string // direccion del servicio
	token string // clave compartida
	http *http.Client // cliente con tiempo maximo
}

// crea el cliente, 5 minutos cubren la espera de cupo, la compilacion y todos los casos
func NewClient(baseURL, token string) *Client {
	return &Client{base: baseURL, token: token, http: &http.Client{Timeout: 5 *time.Minute}}
}

// manda el codigo al servicio y devuelve el resultado, si el servicio falla marca Unavailable
func (c *Client) CompileAndTest(ctx context.Context, code, stdin string, tests []model.TestCase) *model.CompileResult {
	body, err := json.Marshal(RunRequest{Code: code, Stdin: stdin, Tests: tests}) // peticion a JSON
	if err != nil {
		return unavailable(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+RunPath, bytes.NewReader(body)) // se cancela si el estudiante se va
	if err != nil {
		return unavailable(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(TokenHeader, c.token) // el sandbox solo atiende al core
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil { // el estudiante cancelo
			return &model.CompileResult{Error: "se canceló la compilación", Unavailable: true}
		}
		return unavailable(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK { // token malo, peticion invalida o servicio caido
		return unavailable(fmt.Errorf("estado %d", resp.StatusCode))
	}
	var out model.CompileResult
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponse)).Decode(&out); err != nil { // lectura con limite
		return unavailable(err)
	}
	return &out
}

// revisa que el servicio responda y que su aislamiento funcione
func (c *Client) Ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second) // el health no debe quedarse esperando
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
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("sandbox responde %d", resp.StatusCode)
	}
	return nil
}

// resultado para cuando el servicio no responde, el detalle va al log 
func unavailable(err error) *model.CompileResult {
	slog.Error("servicio sandbox no disponible", "error", err)
	return &model.CompileResult{Error: "el servicio de compilación no está disponible, intenta de nuevo en un momento", Unavailable: true}
}