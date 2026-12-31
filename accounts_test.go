package main

import (
	"strings"
	"testing"
)

func TestNewUserName(t *testing.T) {
	for n, want := range map[string]bool{"maria": true, "ana-2": true, "": false, "-G": false, "Maria": false, "joão": false, "a b": false, "a:b": false, "a\nb": false, "../x": false, "2ana": false, strings.Repeat("a", 33): false} {
		if reNewUser.MatchString(n) != want {
			t.Errorf("nome %q: esperado %v", n, want)
		}
	}
}

func TestNewPassword(t *testing.T) {
	for pw, want := range map[string]bool{"segredo:1 é": true, "ççççãããã": true, "curta": false, "": false, "mariazinha": false,
		"boa-senha\nroot:invadido": false, "com\x00nulo-aqui": false, "\xff\xfe-invalida": false, strings.Repeat("x", 201): false} {
		if err := checkNewPassword("mariazinha", pw); (err == nil) != want {
			t.Errorf("senha %q: %v", pw, err)
		}
	}
}

func TestNoPassword(t *testing.T) {
	m := noPassword("a:$y$x:1::::::\nb:!:1::::::\nc:!$y$x:1::::::\nd::1::::::\ne:*:1::::::\n")
	if m["a"] || !m["b"] || !m["c"] || !m["d"] || !m["e"] {
		t.Errorf("contas bloqueadas: %v", m)
	}
}
