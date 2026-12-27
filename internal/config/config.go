package config

import (
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Config holds all application configuration.
type Config struct {
	Host string // direccion IP donde escucha el backend
	Port string // puerto del backend
	GppPath string // ruta del compilador g++
	Sandbox string // "bwrap" (aislamiento real) o "none" (solo desarrollo)
	DataDir string // carpeta de la base de datos y los adjuntos
	SessionTTL time.Duration // cuanto dura una sesion iniciada
	TeacherCode string // código para registrar cuentas docentes; vacío = deshabilitado
	CookieSecure bool // la cookie solo viaja por https
	CompileTimeout time.Duration // tiempo maximo de compilacion
	RunTimeout time.Duration // tiempo maximo de ejecucion del programa
	MaxOutputSize int // tamaño maximo de la salida en bytes
	MaxSandboxes int // programas que compilan o corren a la vez
	OllamaBaseURL string // direccion del servidor de Ollama
	OllamaModel string // modelo de IA que se usa
	OllamaTimeout int // segundos maximos por respuesta de la IA
	OllamaContextSize int // tamaño del contexto del modelo en tokens
	OllamaThink string // "auto" (según el modelo), "true" o "false": razonamiento antes de responder
	OllamaKeepAlive string // cuánto tiempo mantiene Ollama el modelo cargado en la GPU
	AllowedOrigins string // origenes del frontend permitidos por CORS
	TrustProxy bool // confiar en la IP que manda el proxy (Caddy o Traefik)
	TrustedProxies string // redes del proxy separadas por coma, vacio es solo la maquina local
	AIRequestsPerHour int // pedidos a la IA por estudiante y por hora
	RetentionDays int // dias que se guardan los datos de un periodo cerrado
	PublicURL string // direccion publica para los enlaces de los correos
	SMTPHost string // servidor de correo
	SMTPPort int // puerto del servidor de correo
	SMTPUser string // usuario del correo
	SMTPPassword string // contraseña del correo
	SMTPFrom string // remitente de los avisos
	DiskMinFreePercent int // porcentaje minimo de disco libre antes de avisar
	SandboxURL string // URL del sandbox para el monitoreo
	SandboxToken string // token secreto para el sandbox compartida 
	SandboxHost string // direccion IP del sandbox para el monitoreo
	SandboxPort string // puerto del sandbox para el monitoreo
	IAURL string // direccion del servicio de IA, vacio usa Ollama directo desde el backend
	IAToken string // clave compartida entre el core y el servicio de IA
	DatabaseURL string // direccion de la base de datos
	AvisosDatabaseURL string // direccion de la base de datos de avisos
	IAHost string // direccion donde escucha el servicio de IA
	IAPort string // puerto del servicio de IA
	AvisosURL string // direccion del servicio de avisos, vacio guarda los avisos en la base del core
	AvisosToken string // clave compartida entre el core y el servicio de avisos
	AvisosHost string // direccion donde escucha el servicio de avisos
	AvisosPort string // puerto del servicio de avisos
}

// Load reads configuration from environment variables with defaults.
func Load() *Config {
	return &Config{
		Host: envOrDefault("HOST", "127.0.0.1"), // solo escucha en la maquina local por defecto
		Port: envOrDefault("PORT", "8080"),
		GppPath: envOrDefault("GPP_PATH", "g++"),
		Sandbox: envOrDefault("SANDBOX", "bwrap"), // aislamiento activado por defecto
		DataDir: envOrDefault("DATA_DIR", "data"),
		SessionTTL: time.Duration(intOrDefault("SESSION_TTL_HOURS", 72)) * time.Hour, // 3 dias de sesion
		TeacherCode: os.Getenv("TEACHER_CODE"),
		CookieSecure: os.Getenv("COOKIE_SECURE") == "true",
		CompileTimeout: durationOrDefault("COMPILE_TIMEOUT_SECS", 10*time.Second),
		RunTimeout: durationOrDefault("RUN_TIMEOUT_SECS", 5*time.Second),
		MaxOutputSize: intOrDefault("MAX_OUTPUT_SIZE", 10240), // 10 KB de salida
		MaxSandboxes: intOrDefault("MAX_SANDBOXES", runtime.NumCPU()), // uno por nucleo de la CPU
		OllamaBaseURL: envOrDefault("OLLAMA_BASE_URL", "http://localhost:11434"),
		OllamaModel: envOrDefault("OLLAMA_MODEL", "llama3.1:8b"),
		OllamaTimeout: intOrDefault("OLLAMA_TIMEOUT", 180), // 3 minutos por respuesta
		OllamaContextSize: intOrDefault("OLLAMA_CONTEXT_SIZE", 6144),
		OllamaThink: envOrDefault("OLLAMA_THINK", "auto"),
		OllamaKeepAlive: envOrDefault("OLLAMA_KEEP_ALIVE", "30m"),
		AllowedOrigins: envOrDefault("ALLOWED_ORIGINS", "http://localhost:3000"),
		TrustProxy: os.Getenv("TRUST_PROXY") == "true",
		TrustedProxies: envTrim("TRUSTED_PROXIES"),
		AIRequestsPerHour: intOrDefault("AI_REQUESTS_PER_HOUR", 20),
		RetentionDays: intOrDefault("RETENTION_DAYS", 180), // 6 meses de conservacion
		PublicURL: strings.TrimRight(envOrDefault("PUBLIC_URL", firstOrigin(os.Getenv("ALLOWED_ORIGINS"))), "/"), // sin barra final, si falta usa el primer origen permitido
		SMTPHost: os.Getenv("SMTP_HOST"),
		SMTPPort: intOrDefault("SMTP_PORT", 587),
		SMTPUser: os.Getenv("SMTP_USER"),
		SMTPPassword: os.Getenv("SMTP_PASSWORD"),
		SMTPFrom: os.Getenv("SMTP_FROM"),
		DiskMinFreePercent: intOrDefault("DISK_MIN_FREE_PERCENT", 10),
		SandboxURL: strings.TrimRight(envTrim("SANDBOX_URL"), "/"), // direccion del servicio sandbox, compila dentro del 
		SandboxToken: envTrim("SANDBOX_TOKEN"), // clave compartida con el sandbox para el monitoreo
		SandboxHost: envOrDefault("SANDBOX_HOST", "localhost"), // direccion del sandbox para el monitoreo
		SandboxPort: envOrDefault("SANDBOX_PORT", "8090"), // puerto del sandbox para el monitoreo
		IAURL: strings.TrimRight(envTrim("IA_URL"), "/"), // sin barra final
		IAToken: envTrim("IA_TOKEN"),
		IAHost: envOrDefault("IA_HOST", "127.0.0.1"), // solo la maquina local
		IAPort: envOrDefault("IA_PORT", "8091"),
		AvisosURL: strings.TrimRight(envTrim("AVISOS_URL"), "/"), // sin barra final
		AvisosToken: envTrim("AVISOS_TOKEN"),
		AvisosHost: envOrDefault("AVISOS_HOST", "127.0.0.1"), // solo la maquina local
		AvisosPort: envOrDefault("AVISOS_PORT", "8092"),
		DatabaseURL: envTrim("DATABASE_URL"),
		AvisosDatabaseURL: envTrim("AVISOS_DATABASE_URL"),
	}
}

// devuelve el primer origen de la lista separada por comas
func firstOrigin(origins string) string {
	first, _, _ := strings.Cut(origins, ",") // corta en la primera coma
	if first = strings.TrimSpace(first); first != "" { // quita espacios y revisa que no quede vacio
		return first
	}
	return "http://localhost:3000" // frontend local por defecto
}

// lee una variable de entorno de texto y si esta vacia usa el valor por defecto
func envOrDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// lee una variable de entorno numerica y si no es un numero usa el valor por defecto
func intOrDefault(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil { // convierte el texto a entero
			return n
		}
	}
	return fallback
}

// lee una variable de entorno en segundos y la convierte en duracion
func durationOrDefault(key string, fallback time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return time.Duration(n) * time.Second // segundos a duracion de Go
		}
	}
	return fallback
}

// valor sin espacios a los lados, un espacio de mas en el .env rompe la URL o el token
func envTrim(key string) string {
	return strings.TrimSpace(os.Getenv(key))
}
