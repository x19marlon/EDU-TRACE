package main

import (
	"context"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"
	"github.com/marlon/edu-trace/internal/compiler"
	"github.com/marlon/edu-trace/internal/config"
	"github.com/marlon/edu-trace/internal/model"
	"github.com/marlon/edu-trace/internal/sandbox"
)

// TestClientAgainstService verifica que el cliente del servicio sandbox funcione correctamente contra un servidor de prueba que usa el compilador local. Se salta la prueba si g++ no está instalado.
func TestClientAgainstService(t *testing.T) {
	if _, err := exec.LookPath("g++"); err != nil {
		t.Skip("g++ no está instalado") // salta la prueba si no hay compilador
	}
	comp := compiler.New(&config.Config{GppPath: "g++", Sandbox: "none", CompileTimeout: 30 * time.Second, RunTimeout: 5 * time.Second, MaxOutputSize: 10240}) // compilador local sin aislamiento para el servidor de prueba
	ts := httptest.NewServer(newMux(comp, "clave"))
	defer ts.Close()

	ok := sandbox.NewClient(ts.URL, "clave") 
	res := ok.CompileAndTest(context.Background(), "#include <iostream>\nint main(){int a;std::cin>>a;std::cout<<a*2;}", "", []model.TestCase{{ID: "t1", Stdin: "21", Expected: "42"}}) // prueba con el caso determinado
	if !res.Success || res.Unavailable || len(res.Tests) != 1 || !res.Tests[0].Passed { // no pasa ni compila el caso
		t.Fatalf("debe compilar y pasar el caso: %+v", res)
	}
	if err := ok.Ping(context.Background()); err != nil { // 
		t.Fatalf("ping: %v", err)
	}

	bad := sandbox.NewClient(ts.URL, "otra") // cliente con clave equivocada
	if res := bad.CompileAndTest(context.Background(), "int main(){}", "", nil); !res.Unavailable || !strings.Contains(res.Error, "no está disponible") { //no esta disponible
		t.Fatalf("con clave equivocada debe quedar no disponible: %+v", res)
	}
	if bad.Ping(context.Background()) == nil {
		t.Fatal("ping con clave equivocada debe fallar") // verificacion con clave
	}
}