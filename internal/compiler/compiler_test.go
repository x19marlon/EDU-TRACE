package compiler

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/marlon/edu-trace/internal/config"
	"github.com/marlon/edu-trace/internal/cpperrors"
	"github.com/marlon/edu-trace/internal/model"
)

func TestOutputMatches(t *testing.T) {
	cases := []struct {
		expected, output, match string
		want                    bool
	}{
		{"Suma: 15", "Ingrese n: Suma: 15\n", model.MatchContains, true},
		{"Suma: 15", "Ingrese n: Suma:   15\r\n", model.MatchContains, true},
		{"Suma: 15", "Suma: 16", model.MatchContains, false},
		{"Suma: 15", "Ingrese n: Suma: 15", model.MatchExact, false},
		{"a\n\nb", "  a  \nb\n\n", model.MatchExact, true},
		{"", "algo", model.MatchContains, false},
	}
	for _, c := range cases {
		if got := OutputMatches(c.expected, c.output, c.match); got != c.want {
			t.Errorf("OutputMatches(%q, %q, %s) = %v", c.expected, c.output, c.match, got)
		}
	}
}

func TestCompileAndTest(t *testing.T) {
	if _, err := exec.LookPath("g++"); err != nil {
		t.Skip("g++ no está instalado")
	}
	c := New(&config.Config{GppPath: "g++", Sandbox: "none", CompileTimeout: 30 * time.Second, RunTimeout: 2 * time.Second, MaxOutputSize: 10240})
	code := `#include <iostream>
using namespace std;
int main() {
    int n, suma = 0;
    cin >> n;
    if (n < 0) { while (true) {} }
    for (int i = 1; i < n; i++) suma += i;
    cout << "Suma: " << suma << endl;
    return 0;
}`
	tests := []model.TestCase{
		{ID: "a", Name: "Uno", Stdin: "1", Expected: "Suma: 1"},
		{ID: "b", Name: "Cero", Stdin: "0", Expected: "Suma: 0", Hidden: true},
		{ID: "c", Name: "Cinco", Stdin: "5", Expected: "Suma: 15", Match: model.MatchExact},
		{ID: "d", Name: "Negativo", Stdin: "-1", Expected: "Suma: 0"},
		{ID: "e", Name: "Negativo 2", Stdin: "-2", Expected: "Suma: 0"},
		{ID: "f", Name: "Después", Stdin: "3", Expected: "Suma: 6"},
	}
	res := c.CompileAndTest(context.Background(), code, "4", tests)
	if !res.Success || res.ProgramOutput != "Suma: 6\n" || len(res.Tests) != len(tests) {
		t.Fatalf("resultado: %+v", res)
	}
	passed := []bool{false, true, false, false, false, false}
	for i, r := range res.Tests {
		if r.Passed != passed[i] || r.TestID != tests[i].ID {
			t.Errorf("caso %s: %+v", tests[i].Name, r)
		}
	}
	if res.Tests[3].Error == "" || res.Tests[5].Error == "" || res.Tests[5].Output != "" {
		t.Fatalf("tras dos tiempos agotados no debe seguir ejecutando: %+v", res.Tests[3:])
	}
	if pub := model.PublicResults(res.Tests); pub[1].Stdin != "" || pub[1].Expected != "" || pub[1].Output != "" || pub[0].Stdin != "1" {
		t.Fatalf("resultados públicos: %+v", pub[:2])
	}

	broken := c.CompileAndTest(context.Background(), "int main() { return x; }", "", tests[:2])
	if broken.Success || len(broken.Tests) != 2 || broken.Tests[0].Passed || broken.Tests[0].Error == "" {
		t.Fatalf("si no compila, los casos deben fallar: %+v", broken.Tests)
	}
}


func TestSandboxLimits(t *testing.T) {
	if _, err := exec.LookPath("g++"); err != nil {
		t.Skip("g++ no está instalado")
	}
	if err := CheckSandbox("bwrap"); err != nil {
		t.Skipf("sin sandbox: %v", err)
	}
	c := New(&config.Config{GppPath: "g++", Sandbox: "bwrap", CompileTimeout: 30 * time.Second, RunTimeout: 5 * time.Second, MaxOutputSize: 10240, MaxSandboxes: 2})
	code := `#include <csignal>
#include <cstdio>
#include <sys/wait.h>
#include <unistd.h>
int main() {
    signal(SIGXFSZ, SIG_IGN);
    int hijos = 0;
    for (int i = 0; i < 200; i++) {
        pid_t p = fork();
        if (p == 0) { sleep(1); _exit(0); }
        if (p < 0) break;
        hijos++;
    }
    while (wait(nullptr) > 0) {}
    static char buf[65536];
    long total = 0;
    for (int f = 0; f < 32; f++) {
        char name[32];
        snprintf(name, sizeof name, "/tmp/f%d", f);
        FILE* out = fopen(name, "w");
        if (!out) break;
        for (int i = 0; i < 16; i++) {
            size_t n = fwrite(buf, 1, sizeof buf, out);
            total += n;
            if (n < sizeof buf) break;
        }
        fclose(out);
    }
    printf("%d %ld\n", hijos, total);
}`
	res := c.CompileAndTest(context.Background(), code, "", nil)
	if !res.Success {
		t.Fatalf("no compiló o no corrió: %+v", res)
	}
	var hijos int
	var total int64
	if _, err := fmt.Sscan(res.ProgramOutput, &hijos, &total); err != nil {
		t.Fatalf("salida %q: %v", res.ProgramOutput, err)
	}
	t.Logf("procesos hijos: %d, bytes en /tmp: %d", hijos, total)
	if hijos >= runMaxProcs {
		t.Errorf("creó %d procesos; el límite es %d", hijos, runMaxProcs)
	}
	if TmpLimited() && total > runTmpBytes {
		t.Errorf("escribió %d bytes en /tmp; el límite es %d", total, runTmpBytes)
	}
}



func TestAutomaticLineBreakAfterInput(t *testing.T) {
	if _, err := exec.LookPath("g++"); err != nil {
		t.Skip("g++ no está instalado")
	}
	sandboxes := []string{"none"}
	if CheckSandbox("bwrap") == nil {
		sandboxes = append(sandboxes, "bwrap")
	}
	for _, sandbox := range sandboxes {
		c := New(&config.Config{GppPath: "g++", Sandbox: sandbox, CompileTimeout: 30 * time.Second, RunTimeout: 3 * time.Second, MaxOutputSize: 10240})
		prompts := `#include <iostream>
#include <string>
using namespace std;
int main() {
    int a, b;
    string nombre;
    cout << "Primero: ";
    cin >> a;
    cout << "Segundo: ";
    cin >> b;
    cin.ignore();
    cout << "Nombre: ";
    getline(cin, nombre);
    cout << nombre << " suma " << a + b << endl;
}`
		tests := []model.TestCase{{ID: "x", Name: "sin salto", Stdin: "1\n2\nAna\n", Expected: "Primero: Segundo: Nombre: Ana suma 3", Match: model.MatchExact}}
		res := c.CompileAndTest(context.Background(), prompts, "1\n2\nAna Maria\n", tests)
		if want := "Primero: \nSegundo: \nNombre: \nAna Maria suma 3\n"; res.ProgramOutput != want {
			t.Errorf("%s: salida %q, se esperaba %q (%+v)", sandbox, res.ProgramOutput, want, res)
		}
		if res.CompilerOutput != "" {
			t.Errorf("%s: el salto automático no debe producir mensajes del compilador: %q", sandbox, res.CompilerOutput)
		}
		if !res.Tests[0].Passed {
			t.Errorf("%s: los casos de prueba se comparan con la salida original: %+v", sandbox, res.Tests[0])
		}

		silent := c.CompileAndTest(context.Background(), "#include <iostream>\nint main(){int n;std::cin>>n;std::cout<<n*2<<'\\n';}", "4", nil)
		if silent.ProgramOutput != "8\n" {
			t.Errorf("%s: sin mensaje previo no debe agregar líneas: %q", sandbox, silent.ProgramOutput)
		}
		eof := c.CompileAndTest(context.Background(), "#include <iostream>\nint main(){int n=7;std::cout<<\"Dato: \";std::cin>>n;std::cout<<n;}", "", nil)
		if eof.ProgramOutput != "Dato: 7" {
			t.Errorf("%s: sin entrada no debe agregar el salto: %q", sandbox, eof.ProgramOutput)
		}
		fast := c.CompileAndTest(context.Background(), "#include <iostream>\nint main(){std::ios::sync_with_stdio(false);int n;std::cout<<\"Dato: \";std::cin>>n;std::cout<<n;}", "3", nil)
		if !fast.Success || fast.ExitCode != 0 || fast.ProgramOutput != "Dato: 3" {
			t.Errorf("%s: un programa con sync_with_stdio(false) debe seguir funcionando: %+v", sandbox, fast)
		}
		broken := c.CompileAndTest(context.Background(), "#include <iostream>\n\nint main() {\n  cout << 1\n}\n", "", nil)
		if got := cpperrors.Explain(broken); len(got) == 0 || got[0].Line != 4 {
			t.Errorf("%s: los errores deben seguir apuntando a la línea correcta: %+v", sandbox, got)
		}
	}
}

func TestCrashMessage(t *testing.T) {
	tests := []struct {
		code int
		want string // fragmento esperado; vacío = sin mensaje
	}{
		{0, ""},
		{1, ""},
		{3, ""},
		{128, ""},
		{134, "excepción no capturada"},
		{136, "división"},
		{137, "memoria"},
		{139, "acceso inválido a memoria"},
		{255, ""},
		{0xC0000005, "acceso inválido a memoria"},
		{0xC0000094, "división"},
	}
	for _, tt := range tests {
		got := crashMessage(tt.code)
		if tt.want == "" && got != "" || !strings.Contains(got, tt.want) {
			t.Errorf("crashMessage(%d) = %q; quería %q", tt.code, got, tt.want)
		}
	}
}

func TestCompileExplainsRuntimeCrashes(t *testing.T) {
	if _, err := exec.LookPath("g++"); err != nil {
		t.Skip("g++ no está instalado")
	}
	c := New(&config.Config{GppPath: "g++", Sandbox: "none", MaxOutputSize: 10240, CompileTimeout: 30 * time.Second, RunTimeout: 5 * time.Second})
	tests := []struct {
		name, code string
		exitCode   int
		errHas     string
	}{
		{"excepción no capturada", "#include <vector>\nint main() { std::vector<int> v(2); return v.at(5); }", 134, "excepción no capturada"},
		{"acceso inválido", "int main() { int *p = nullptr; *p = 1; return 0; }", 139, "acceso inválido a memoria"},
		{"return distinto de 0", "int main() { return 3; }", 3, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := c.Compile(context.Background(), tt.code, "")
			if !res.Success {
				t.Fatalf("no compiló: %s", res.CompilerOutput)
			}
			if res.ExitCode != tt.exitCode {
				t.Errorf("código de salida = %d; quería %d", res.ExitCode, tt.exitCode)
			}
			if tt.errHas == "" && res.Error != "" || !strings.Contains(res.Error, tt.errHas) {
				t.Errorf("error = %q; quería %q", res.Error, tt.errHas)
			}
		})
	}
}

// el programa del estudiante no debe poder leer las variables del servidor en /proc
func TestSandboxHidesServerEnv(t *testing.T) {
	if _, err := exec.LookPath("g++"); err != nil {
		t.Skip("g++ no está instalado")
	}
	if err := CheckSandbox("bwrap"); err != nil {
		t.Skipf("sin sandbox: %v", err)
	}
	t.Setenv("EDUTRACE_SECRETO_PRUEBA", "clave-que-no-debe-salir") // simula SANDBOX_TOKEN y las claves del .env
	c := New(&config.Config{GppPath: "g++", Sandbox: "bwrap", CompileTimeout: 30 * time.Second, RunTimeout: 5 * time.Second, MaxOutputSize: 10240, MaxSandboxes: 2})
	code := `#include <dirent.h>
#include <fstream>
#include <iostream>
#include <iterator>
int main() {
    DIR* d = opendir("/proc");
    while (dirent* e = readdir(d)) {
        std::ifstream f(std::string("/proc/") + e->d_name + "/environ");
        std::string s((std::istreambuf_iterator<char>(f)), {});
        for (char& c : s) if (!c) c = ' ';
        if (!s.empty()) std::cout << e->d_name << ": " << s << "\n";
    }
}`
	res := c.CompileAndTest(context.Background(), code, "", nil)
	if !res.Success {
		t.Fatalf("no compiló o no corrió: %+v", res)
	}
	if strings.Contains(res.ProgramOutput, "clave-que-no-debe-salir") {
		t.Fatalf("el programa leyó el entorno del servidor:\n%s", res.ProgramOutput)
	}
}
