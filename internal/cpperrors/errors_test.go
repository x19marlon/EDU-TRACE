package cpperrors

import (
	"strings"
	"testing"
	"github.com/marlon/edu-trace/internal/model"
)

func TestNormalizeAndExplainErrors(t *testing.T) {
	cases := []struct{ in, norm, explains string }{
		{"‘suma’ was not declared in this scope", "'…' was not declared in this scope", "no está declarada"},
		{"'cout' was not declared in this scope", "'cout' was not declared in this scope", "#include <iostream>"},
		{"expected ‘;’ before ‘return’", "expected ';' before 'return'", "punto y coma"},
		{"no match for ‘operator>>’ (operand types are ‘std::ostream’ and ‘int’)", "no match for 'operator>>' (operand types are '…' and 'int')", "cin >> x"},
		{"expected ‘,’ or ‘;’ before ‘for’", "expected ',' or ';' before 'for'", "punto y coma"},
		{"algo raro", "algo raro", ""},
	}
	for _, c := range cases {
		got := NormalizeError(c.in)
		if got != c.norm {
			t.Errorf("NormalizeError(%q) = %q", c.in, got)
		}
		if exp := ExplainError(got); (c.explains == "") != (exp == "") || !strings.Contains(exp, c.explains) {
			t.Errorf("ExplainError(%q) = %q", got, exp)
		}
	}
	if msg, _ := DescribeRuntime("", 136); msg != "División entera por cero" {
		t.Errorf("136: %q", msg)
	}
	if msg, _ := DescribeRuntime("se agotó el tiempo de ejecución", -1); !strings.Contains(msg, "tiempo") {
		t.Errorf("tiempo: %q", msg)
	}
}

func TestExplain(t *testing.T) {
	res := &model.CompileResult{CompilerOutput: "main.cpp: In function 'int main()':\nmain.cpp:5:5: error: 'cout' was not declared in this scope\nmain.cpp:5:5: error: 'cout' was not declared in this scope\nmain.cpp:7:1: error: expected ';' before '}' token\nmain.cpp:9:3: error: algo que no conocemos"}
	got := Explain(res)
	if len(got) != 2 || got[0].Line != 5 || !strings.Contains(got[0].Explanation, "#include <iostream>") || got[1].Line != 7 {
		t.Fatalf("explicaciones: %+v", got)
	}
	run := Explain(&model.CompileResult{Success: true, ExitCode: 136})
	if len(run) != 1 || run[0].Message != "División entera por cero" {
		t.Fatalf("error al ejecutar: %+v", run)
	}
	if len(Explain(&model.CompileResult{Success: true})) != 0 {
		t.Fatal("un programa que funciona no necesita explicaciones")
	}
}