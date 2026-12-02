package mail

import (
	"bytes"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"time"
)

const timeout = 30 * time.Second // tiempo maximo de toda la conversacion con el servidor de correo

// datos de conexion al servidor SMTP
type Config struct {
	Host string // servidor de correo
	Port int // puerto, 465 usa TLS directo y 587 usa STARTTLS
	User string // usuario para autenticarse
	Password string // contraseña del usuario
	From string // direccion del remitente
}

// el correo esta activo solo si hay servidor y remitente
func (c Config) Enabled() bool { return c.Host != "" && c.From != "" }

// correo que se va a enviar
type Message struct {
	To string // destinatario
	Subject string // asunto
	Body string // cuerpo en texto plano
}

// quita los saltos de linea de un encabezado para evitar que se inyecten encabezados falsos
func headerSafe(s string) string {
	return strings.Join(strings.Fields(strings.NewReplacer("\r", " ", "\n", " ").Replace(s)), " ") // cambia saltos por espacios y junta los espacios repetidos
}

// arma el correo completo con encabezados y cuerpo codificado
func (c Config) build(m Message) ([]byte, error) {
	from, err := mail.ParseAddress(c.From) // valida el remitente
	if err != nil {
		return nil, fmt.Errorf("SMTP_FROM no es una dirección válida: %w", err)
	}
	to, err := mail.ParseAddress(m.To) // valida el destinatario
	if err != nil {
		return nil, fmt.Errorf("destinatario inválido: %w", err)
	}
	id := make([]byte, 12) // bytes aleatorios para el identificador del mensaje
	if _, err := rand.Read(id); err != nil {
		return nil, err
	}
	domain := from.Address[strings.LastIndex(from.Address, "@")+1:] // dominio del remitente
	var b bytes.Buffer // aqui se escribe el correo
	// encabezados del correo
	for _, h := range [][2]string{
		{"From", from.String()},
		{"To", to.String()},
		{"Subject", mime.QEncoding.Encode("utf-8", headerSafe(m.Subject))}, // asunto codificado para que acepte tildes
		{"Date", time.Now().Format(time.RFC1123Z)},
		{"Message-ID", "<" + hex.EncodeToString(id) + "@" + domain + ">"},
		{"MIME-Version", "1.0"},
		{"Content-Type", "text/plain; charset=utf-8"},
		{"Content-Transfer-Encoding", "quoted-printable"},
		{"Auto-Submitted", "auto-generated"}, // indica que es automatico para que no respondan las autorrespuestas
	} {
		b.WriteString(h[0] + ": " + h[1] + "\r\n") // cada encabezado termina en CRLF
	}
	b.WriteString("\r\n") // linea vacia que separa encabezados y cuerpo
	qp := quotedprintable.NewWriter(&b) // codificador del cuerpo
	if _, err := qp.Write([]byte(strings.ReplaceAll(strings.ReplaceAll(m.Body, "\r\n", "\n"), "\n", "\r\n"))); err != nil { // normaliza los saltos de linea a CRLF
		return nil, err
	}
	if err := qp.Close(); err != nil { // termina de escribir lo pendiente
		return nil, err
	}
	return b.Bytes(), nil
}

// abre la conexion con el servidor SMTP, activa TLS y se autentica
func (c Config) dial() (*smtp.Client, error) {
	addr := net.JoinHostPort(c.Host, strconv.Itoa(c.Port)) // direccion host:puerto
	dialer := &net.Dialer{Timeout: timeout}
	var conn net.Conn
	var err error
	if c.Port == 465 { // puerto con TLS desde el inicio
		conn, err = tls.DialWithDialer(dialer, "tcp", addr, &tls.Config{ServerName: c.Host})
	} else { // conexion normal que despues sube a TLS
		conn, err = dialer.Dial("tcp", addr)
	}
	if err != nil {
		return nil, err
	}
	conn.SetDeadline(time.Now().Add(timeout)) // limite de tiempo para toda la conversacion
	client, err := smtp.NewClient(conn, c.Host) // cliente SMTP sobre la conexion
	if err != nil {
		conn.Close()
		return nil, err
	}
	if c.Port != 465 {
		if ok, _ := client.Extension("STARTTLS"); ok { // el servidor permite cifrar la conexion
			if err := client.StartTLS(&tls.Config{ServerName: c.Host}); err != nil {
				client.Close()
				return nil, err
			}
		}
	}
	if c.User != "" { // se autentica solo si hay usuario
		if err := client.Auth(smtp.PlainAuth("", c.User, c.Password, c.Host)); err != nil {
			client.Close()
			return nil, err
		}
	}
	return client, nil
}

// envia un correo
func (c Config) Send(m Message) error {
	data, err := c.build(m) // arma el correo
	if err != nil {
		return err
	}
	from, _ := mail.ParseAddress(c.From) // ya se valido en build
	to, _ := mail.ParseAddress(m.To)
	client, err := c.dial() // conecta con el servidor
	if err != nil {
		return err
	}
	defer client.Close() // cierra la conexion al terminar
	if err := client.Mail(from.Address); err != nil { // indica el remitente
		return err
	}
	if err := client.Rcpt(to.Address); err != nil { // indica el destinatario
		return err
	}
	w, err := client.Data() // empieza a enviar el contenido
	if err != nil {
		return err
	}
	if _, err := w.Write(data); err != nil {
		return err
	}
	if err := w.Close(); err != nil { // termina el contenido
		return err
	}
	return client.Quit() // cierra la sesion SMTP
}

// indica si el servidor rechazo el correo de forma definitiva (codigos 5xx), en ese caso no se reintenta
func Permanent(err error) bool {
	var proto *textproto.Error
	return errors.As(err, &proto) && proto.Code >= 500
}
