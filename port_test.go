package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func freeTestPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func call(port int, tok, method, path, body string) (int, map[string]any) {
	r, _ := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d/api/%s", port, path), bytes.NewBufferString(body))
	r.Header.Set("Authorization", "Bearer "+tok)
	c := http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	res, err := c.Do(r)
	if err != nil {
		return 0, nil
	}
	defer res.Body.Close()
	v := map[string]any{}
	_ = json.NewDecoder(res.Body).Decode(&v)
	return res.StatusCode, v
}

func waitDown(t *testing.T, port int) {
	t.Helper()
	for i := 0; i < 50; i++ {
		if code, _ := call(port, "", "GET", "status", ""); code == 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("a porta %d deveria ter fechado", port)
}

func TestPortChange(t *testing.T) {
	s := testServer(t)
	p := s.ports
	p.wait, p.keep = 300*time.Millisecond, 100*time.Millisecond
	a, b := freeTestPort(t), freeTestPort(t)
	os.WriteFile(p.file, []byte("# nota\nPAINEL_ADDR=velho\nPAINEL_CERT=x"), 0o600)
	if err := p.open(fmt.Sprintf("127.0.0.1:%d", a)); err != nil {
		t.Fatal(err)
	}
	go p.run(&http.Server{Handler: s.routes()}, "", "")
	admin, _ := login(s.auth, "chefe", "certa")
	comum, _ := login(s.auth, "comum", "certa")
	ask := fmt.Sprintf(`{"port":%d}`, b)

	if code, _ := call(a, comum, "POST", "port", ask); code != 403 {
		t.Errorf("usuário comum mudou a porta: %d", code)
	}
	busy, _ := net.Listen("tcp", "127.0.0.1:0")
	defer busy.Close()
	if code, _ := call(a, admin, "POST", "port", fmt.Sprintf(`{"port":%d}`, busy.Addr().(*net.TCPAddr).Port)); code != 409 {
		t.Errorf("porta ocupada: %d", code)
	}
	for _, bad := range []int{0, 70000, a} {
		if code, _ := call(a, admin, "POST", "port", fmt.Sprintf(`{"port":%d}`, bad)); code != 400 {
			t.Errorf("porta %d: %d", bad, code)
		}
	}

	// Sem confirmação, volta sozinho e não grava nada.
	code, v := call(a, admin, "POST", "port", ask)
	if code != 200 {
		t.Fatal(code, v)
	}
	if code, _ := call(b, "", "GET", "status", ""); code != 200 {
		t.Error("a porta nova deveria atender durante a troca")
	}
	waitDown(t, b)
	if code, _ := call(a, admin, "GET", "port", ""); code != 200 {
		t.Error("a porta antiga deveria continuar")
	}
	if got := fileAddr(p.file); got != "velho" {
		t.Errorf("gravou sem confirmação: %q", got)
	}
	if code, _ := call(a, "", "POST", "port/confirm", fmt.Sprintf(`{"code":%q}`, v["code"])); code != 410 {
		t.Errorf("código vencido: %d", code)
	}

	// Com confirmação pela porta nova, fica nela.
	p.wait = time.Minute
	_, v = call(a, admin, "POST", "port", ask)
	confirm := fmt.Sprintf(`{"code":%q}`, v["code"])
	if code, _ := call(a, "", "POST", "port/confirm", confirm); code != 400 {
		t.Errorf("confirmou pela porta antiga: %d", code)
	}
	if code, _ := call(b, "", "POST", "port/confirm", `{"code":""}`); code != 410 {
		t.Errorf("confirmou sem código: %d", code)
	}
	code, v = call(b, "", "POST", "port/confirm", confirm)
	if code != 200 {
		t.Fatal(code, v)
	}
	if code, me := call(b, v["token"].(string), "GET", "me", ""); code != 200 || me["user"] != "chefe" {
		t.Errorf("sessão na porta nova: %d %v", code, me)
	}
	waitDown(t, a)
	conf, _ := os.ReadFile(p.file)
	if want := fmt.Sprintf("# nota\nPAINEL_ADDR=127.0.0.1:%d\nPAINEL_CERT=x", b); string(conf) != want {
		t.Errorf("configuração:\n%s", conf)
	}
	if got := readLine(p.now); got != fmt.Sprint(b) {
		t.Errorf("porta-atual: %s", got)
	}
	// Dá para voltar à porta anterior.
	if code, v := call(b, admin, "POST", "port", fmt.Sprintf(`{"port":%d}`, a)); code != 200 {
		t.Errorf("volta: %d %v", code, v)
	}
	call(b, admin, "DELETE", "port", "")
	waitDown(t, a)
}

func TestPortFallback(t *testing.T) {
	p := testServer(t).ports
	busy, _ := net.Listen("tcp", "127.0.0.1:0")
	defer busy.Close()
	n := busy.Addr().(*net.TCPAddr).Port
	if err := p.open(busy.Addr().String()); err != nil {
		t.Fatal(err)
	}
	defer p.cur.stop()
	if p.cur.port < fallbackPort || p.saved != n {
		t.Errorf("em uso %d, gravada %d", p.cur.port, p.saved)
	}
}

func TestSaveAddr(t *testing.T) {
	f := t.TempDir() + "/conf"
	if got := fileAddr(f); got != ":80" {
		t.Errorf("padrão: %q", got)
	}
	for _, addr := range []string{":81", "[::1]:82"} {
		if err := saveAddr(f, addr); err != nil || fileAddr(f) != addr {
			t.Errorf("%s: %v %q", addr, err, fileAddr(f))
		}
	}
	if b, _ := os.ReadFile(f); strings.Count(string(b), "\n") != 1 {
		t.Errorf("%q", b)
	}
}

func TestParsePublished(t *testing.T) {
	got := parsePublished([]byte(`{"services":{"a":{"ports":[{"published":"80","protocol":"tcp"},{"published":"53","protocol":"udp"},{"target":9}]},"b":{"ports":[{"published":443}]},"c":{}}}`))
	slices.Sort(got)
	if !slices.Equal(got, []int{80, 443}) {
		t.Error(got)
	}
}
