package advices

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
	"github.com/marlon/edu-trace/internal/model"
)

// cliente HTTP que usa el core, cumple la interfaz Notices de handler
type Client struct {
	base string // direccion del servicio
	token string // clave compartida
	http *http.Client // con tiempo maximo, ninguna peticion de avisos es larga
}

// crea el cliente
func NewClient(baseURL, token string) *Client {
	return &Client{base: baseURL, token: token, http: &http.Client{Timeout: 10 * time.Second}}
}

// manda un evento del outbox, si falla el dispatcher lo reintenta
func (c *Client) Send(ctx context.Context, id int64, topic string, payload []byte) error {
	return c.do(ctx, http.MethodPost, EventsPath, Event{ID: id, Topic: topic, Payload: payload}, nil)
}

// ultimos avisos del usuario
func (c *Client) List(ctx context.Context, userID string) (*model.NotificationList, error) {
	var out model.NotificationList
	if err := c.do(ctx, http.MethodGet, userPath(userID, "notifications"), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// marca avisos como leidos
func (c *Client) MarkRead(ctx context.Context, userID string, ids []int64) error {
	return c.do(ctx, http.MethodPost, userPath(userID, "notifications/read"), map[string][]int64{"ids": ids}, nil)
}

// activa o desactiva los correos
func (c *Client) SetEmail(ctx context.Context, userID string, on bool) error {
	return c.do(ctx, http.MethodPut, userPath(userID, "email"), map[string]bool{"enabled": on}, nil)
}

// todos los avisos del usuario para la exportacion
func (c *Client) Export(ctx context.Context, userID string) ([]model.Notification, error) {
	var out []model.Notification
	err := c.do(ctx, http.MethodGet, userPath(userID, "export"), nil, &out)
	return out, err
}

// revisa que el servicio y su base respondan
func (c *Client) Ping(ctx context.Context) error {
	return c.do(ctx, http.MethodGet, HealthPath, nil, nil)
}

// ruta de un usuario con el id escapado
func userPath(userID, rest string) string {
	return "/users/" + url.PathEscape(userID) + "/" + rest
}

// manda la peticion con la clave y decodifica la respuesta si out no es nil
func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil { // peticion con cuerpo JSON
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(TokenHeader, c.token) // el servicio solo atiende al core
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("servicio de avisos: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 { // 401, 400 o 500
		return fmt.Errorf("servicio de avisos responde %d en %s", resp.StatusCode, path)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(out)
}
