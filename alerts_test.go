package main

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const testToken = "123456789:AAEabcdefghijklmnopqrstuvwxyz"

// fakeTelegram responde como a API do Telegram e guarda as mensagens enviadas.
type fakeTelegram struct {
	mu   sync.Mutex
	sent []string
	fail int
}

func (f *fakeTelegram) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	method, ok := strings.CutPrefix(r.URL.Path, "/bot"+testToken+"/")
	code := f.fail
	if !ok {
		code = 401
	}
	if code != 0 {
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(map[string]any{"ok": false, "error_code": code})
		return
	}
	var res any = true
	switch method {
	case "getMe":
		res = map[string]string{"username": "teste_bot"}
	case "getUpdates":
		msg := func(id int, first string) any {
			return map[string]any{"message": map[string]any{"chat": map[string]any{"id": id, "type": "private", "first_name": first}}}
		}
		res = []any{msg(1, "Estranho"), msg(2, "Vicente"), msg(2, "Vicente"), map[string]any{"my_chat_member": 1}}
	case "sendMessage":
		var in struct {
			Chat int64 `json:"chat_id"`
			Text string
		}
		json.NewDecoder(r.Body).Decode(&in)
		f.sent = append(f.sent, in.Text)
	}
	json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": res})
}

func (f *fakeTelegram) take() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := strings.Join(f.sent, "\n--\n")
	f.sent = nil
	return s
}

func testAlerts(t *testing.T) (*alerts, *fakeTelegram) {
	f := &fakeTelegram{}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	a := newAlerts(t.TempDir(), func() string { return "servidor" })
	a.telegram.base = srv.URL
	return a, f
}

func connect(t *testing.T, a *alerts) {
	t.Helper()
	if err := a.change(func(c *alertConfig) {
		c.Telegram = &telegramConf{Token: testToken, Bot: "teste_bot", Chat: 2, Name: "Vicente"}
	}); err != nil {
		t.Fatal(err)
	}
}

func TestTelegramSetup(t *testing.T) {
	a, f := testAlerts(t)
	req := func(body string) *http.Request { return httptest.NewRequest("POST", "/", strings.NewReader(body)) }
	if _, err := a.telegramStart(req(`{"token":"123456789:AAEabcdefghijklmnopqrstuvwxyX"}`)); err == nil {
		t.Error("código errado aceito")
	}
	if _, err := a.telegramStart(req(`{"token":" ` + testToken + ` "}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := a.telegramFinish(req(`{"chat":2}`)); err == nil {
		t.Error("aceitou uma conversa que ninguém viu")
	}
	cs, err := a.telegram.chats()
	if err != nil || len(cs) != 2 || cs[0].Name != "Vicente" {
		t.Fatalf("conversas: %+v %v", cs, err)
	}
	if _, err := a.telegramFinish(req(`{"chat":2}`)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.take(), "Funcionou") {
		t.Error("faltou a mensagem de teste")
	}
	v, _ := a.view(nil)
	b, _ := json.Marshal(v)
	if strings.Contains(string(b), testToken) || !strings.Contains(string(b), "Vicente") {
		t.Errorf("a tela recebeu o código do robô ou não recebeu o nome: %s", b)
	}
	if fi, err := os.Stat(a.file); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("arquivo com senhas aberto a outros: %v %v", fi, err)
	}
	a.telegram.base = "http://127.0.0.1:1"
	if err := a.telegram.send(*a.st.Config.Telegram, "x"); err == nil || strings.Contains(err.Error(), "AAE") {
		t.Errorf("erro de rede não pode mostrar o código: %v", err)
	}
}

func TestReportOnce(t *testing.T) {
	a, f := testAlerts(t)
	bad := func(level int) findings {
		return findings{bad: []problem{{Key: "space:x", Level: level, Title: "Disco enchendo", Text: "t", Done: "voltou"}}}
	}
	step := func(want string, fd findings) {
		t.Helper()
		a.report(alertSpace, fd)
		a.flush(time.Now())
		got := f.take()
		if want == "" && got != "" || !strings.Contains(got, want) || strings.Contains(got, "--") {
			t.Errorf("mensagem %q, esperado %q", got, want)
		}
	}
	step("", bad(1)) // sem conta conectada
	connect(t, a)
	step("Disco enchendo", bad(1)) // o problema antigo é avisado ao conectar
	step("", bad(1))
	b := newAlerts(filepath.Dir(a.file), a.host) // reinício do painel
	b.telegram.base = a.telegram.base
	a = b
	step("", bad(1))
	step("Disco enchendo", bad(2))
	step("", findings{}) // disco desconectado: nem repete nem diz que resolveu
	step("voltou", findings{ok: []string{"space:x"}})
	step("", findings{ok: []string{"space:x"}})
	step("Disco enchendo", bad(1))
	step("", findings{forget: []string{"space:x"}})
	_ = a.change(func(c *alertConfig) { c.Kinds[alertSpace] = false })
	step("", bad(1))
}

func TestRetry(t *testing.T) {
	a, f := testAlerts(t)
	connect(t, a)
	f.fail = 500
	a.notify(alertBackup, "primeiro", "x")
	a.notify(alertBackup, "segundo", "x")
	now := time.Now()
	a.flush(now)
	f.fail = 0
	a.flush(now.Add(time.Second))
	if f.take() != "" {
		t.Error("tentou de novo sem esperar")
	}
	if a.errs["telegram"] == "" {
		t.Error("a tela precisa mostrar o erro")
	}
	a.flush(now.Add(time.Hour))
	if got := f.take(); !strings.Contains(got, "Aconteceu em") || strings.Index(got, "primeiro") > strings.Index(got, "segundo") || strings.Count(got, "Servidor:") != 2 {
		t.Errorf("fila: %q", got)
	}
	if len(a.st.Queue) != 0 || a.errs["telegram"] != "" {
		t.Error("a fila deveria estar vazia e sem erro")
	}
	f.fail = 500
	a.notify(alertBackup, "velho", "x")
	a.flush(now.Add(5 * 24 * time.Hour))
	if len(a.st.Queue) != 0 {
		t.Error("aviso vencido continua na fila")
	}
}

func TestJudgeSpace(t *testing.T) {
	no, yes := func(string) bool { return false }, func(string) bool { return true }
	for _, c := range []struct {
		used   uint64
		active func(string) bool
		level  int
		ok     bool
	}{{50, no, 0, true}, {89, no, 0, true}, {89, yes, 0, false}, {87, yes, 0, true}, {90, no, 1, false}, {99, yes, 2, false}} {
		f := judgeSpace([]space{{"k", "O disco em /mnt/a", c.used * 1e9, (100 - c.used) * 1e9}}, 90, c.active)
		level := 0
		if len(f.bad) > 0 {
			level = f.bad[0].Level
		}
		if level != c.level || (len(f.ok) > 0) != c.ok {
			t.Errorf("%d%%: %+v", c.used, f)
		}
	}
	if bytesText(1_500_000_000) != "1,5 GB" || bytesText(1_000_000_000_000) != "1 TB" || bytesText(82_400_000_000) != "82 GB" {
		t.Error("tamanhos: ", bytesText(1_500_000_000), bytesText(1_000_000_000_000), bytesText(82_400_000_000))
	}
}

func TestJudgeHealth(t *testing.T) {
	lv := func(v smartView) int {
		if f := judgeHealth("k", "HD", v); len(f.bad) > 0 {
			return f.bad[0].Level
		}
		return 0
	}
	if lv(smartView{Passed: true}) != 0 || lv(smartView{Passed: true, WearUsed: 95}) == 0 {
		t.Error("disco bom ou gasto mal avaliado")
	}
	if a, b, c := lv(smartView{Passed: true, Realloc: 8}), lv(smartView{Passed: true, Realloc: 9}), lv(smartView{Passed: true, Pending: 16}); a == 0 || a != b || c <= b {
		t.Error("só deve avisar de novo quando dobrar", a, b, c)
	}
	if lv(smartView{}) != 1000 {
		t.Error("disco falhando precisa ser o mais grave")
	}
	if !smartAsleep([]byte(`{"smartctl":{"messages":[{"string":"Device is in STANDBY mode, exit(2)","severity":"information"}],"exit_status":2}}`)) || smartAsleep([]byte(`{"smart_status":{"passed":true}}`)) {
		t.Error("disco em repouso mal reconhecido")
	}
}

func TestAppWatch(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	var w *appWatch
	var info exitInfo
	var busy bool
	ev := func(action string, attrs map[string]string) {
		e := dockerEvent{Action: action, TimeNano: now.UnixNano()}
		e.Actor.ID, e.Actor.Attributes = "a", attrs
		w.event(e)
	}
	known := []string{}
	check := func(state string) findings {
		now = now.Add(30 * time.Second)
		cs := []container{}
		if state != "" {
			cs = append(cs, container{ID: "a", State: state, Labels: map[string]string{"com.docker.compose.project": "app"}})
		}
		return w.check(now, cs, known, func(string) (exitInfo, error) { return info, nil }, func(container) string { return "App" }, func(string) bool { return busy })
	}
	reset := func() { w, info, busy = newAppWatch(), exitInfo{Code: 1}, false; check("running") }

	reset() // caiu sozinho
	ev("die", nil)
	if len(check("exited").bad) != 0 || len(check("exited").bad) != 1 {
		t.Error("deveria avisar na segunda conferência")
	}
	ev("start", nil)
	if len(check("running").ok) != 0 {
		t.Error("cedo demais para dizer que voltou")
	}
	now = now.Add(loopWindow)
	if len(check("running").ok) != 1 {
		t.Error("deveria dizer que voltou")
	}

	reset() // parado por alguém
	ev("kill", map[string]string{"signal": "15"})
	ev("die", nil)
	ev("stop", nil)
	check("exited")
	if f := check("exited"); len(f.bad) != 0 || len(f.forget) != 1 {
		t.Error("parada pedida não é problema", f)
	}

	reset() // sinal de parada diferente, só o stop revela
	ev("kill", map[string]string{"signal": "28"})
	ev("die", nil)
	ev("stop", nil)
	check("exited")
	if len(check("exited").bad) != 0 {
		t.Error("parada pedida com outro sinal não é problema")
	}

	reset() // terminou o trabalho
	info.Code = 0
	ev("die", nil)
	check("exited")
	if len(check("exited").bad) != 0 {
		t.Error("sair com código 0 não é problema")
	}

	reset() // reinicia sem parar, mesmo que a conferência o veja ligado
	for range 3 {
		ev("die", nil)
		ev("start", nil)
	}
	if f := check("running"); len(f.bad) != 1 || !strings.Contains(f.bad[0].Text, "reiniciando") {
		t.Error("deveria avisar do reinício sem fim", f)
	}

	reset() // o painel está atualizando
	busy = true
	check("exited")
	if len(check("exited").bad) != 0 {
		t.Error("não deve avisar durante uma tarefa do painel")
	}

	w = newAppWatch() // já estava parado quando o painel ligou
	check("exited")
	if len(check("exited").bad) != 0 {
		t.Error("não deve avisar do que já estava parado")
	}
	known = []string{"app:a", "space:x"}
	if f := check(""); len(f.forget) != 1 {
		t.Error("removido deve ser esquecido", f)
	}
}

// fakeSMTP aceita uma mensagem por STARTTLS (ou TLS direto) e a devolve.
func fakeSMTP(t *testing.T, startTLS bool) (port int, pool *x509.CertPool, got chan string) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "localhost"}, DNSNames: []string{"localhost"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	pool = x509.NewCertPool()
	pool.AddCert(cert)
	conf := &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	l, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	got = make(chan string, 1)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				r, secure := bufio.NewReader(c), false
				say := func(s string) { io.WriteString(c, s+"\r\n") }
				say("220 ola")
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					switch cmd := strings.ToUpper(strings.Fields(line + " x")[0]); cmd {
					case "EHLO":
						if startTLS && !secure {
							say("250-x\r\n250 STARTTLS")
						} else {
							say("250-x\r\n250 AUTH PLAIN")
						}
					case "STARTTLS":
						say("220 ok")
						c = tls.Server(c, conf)
						r, secure = bufio.NewReader(c), true
					case "AUTH":
						if b, _ := base64.StdEncoding.DecodeString(strings.Fields(line)[2]); string(b) != "\x00eu@x.com\x00certa" {
							say("535 nao")
							continue
						}
						say("235 ok")
					case "DATA":
						say("354 manda")
						var sb strings.Builder
						for {
							l, _ := r.ReadString('\n')
							if l == ".\r\n" || l == "" {
								break
							}
							sb.WriteString(l)
						}
						got <- sb.String()
						say("250 ok")
					case "QUIT":
						say("221 tchau")
						return
					default:
						say("250 ok")
					}
				}
			}()
		}
	}()
	return l.Addr().(*net.TCPAddr).Port, pool, got
}

func TestEmail(t *testing.T) {
	port, pool, got := fakeSMTP(t, true)
	c := emailConf{Host: "localhost", Port: port, User: "eu@x.com", Password: "certa", To: "outro@y.com"}
	if err := (&mailer{}).send(c, "a", "b"); err == nil {
		t.Error("aceitou um certificado desconhecido")
	}
	m := &mailer{roots: pool}
	if err := m.send(c, "Avisos\r\nBcc: z@z.com é", "Atenção\n.\nfim"); err != nil {
		t.Fatal(err)
	}
	msg := <-got
	head, body, _ := strings.Cut(msg, "\r\n\r\n")
	b, _ := base64.StdEncoding.DecodeString(strings.ReplaceAll(strings.TrimSpace(body), "\r\n", ""))
	if string(b) != "Atenção\r\n.\r\nfim" || strings.Contains(head, "\nBcc:") {
		t.Errorf("mensagem:\n%s\n%q", head, b)
	}
	c.Password = "errada"
	if err := m.send(c, "a", "b"); err == nil || !strings.Contains(err.Error(), "senha de app") {
		t.Errorf("senha errada: %v", err)
	}
	c.Password = "certa"
	port, pool, _ = fakeSMTP(t, false)
	c.Port = port
	if err := (&mailer{roots: pool}).send(c, "a", "b"); err == nil || !strings.Contains(err.Error(), "protegida") {
		t.Errorf("mandou a senha sem proteção: %v", err)
	}
	for _, to := range []string{"", "x", "a@b.com\r\nBcc: c@d.com", "Nome <a@b.com>"} {
		if (&emailConf{Host: "h", Port: 1, User: "eu@x.com", Password: "p", To: to}).check() == nil {
			t.Errorf("aceitou o endereço %q", to)
		}
	}
}

// Trocar o servidor de envio não pode mandar a senha guardada para outro lugar.
func TestEmailKeepsPassword(t *testing.T) {
	a, _ := testAlerts(t)
	a.st.Config.Email = &emailConf{Host: "h", Port: 1, User: "eu@x.com", Password: "certa", To: "eu@x.com"}
	r := httptest.NewRequest("POST", "/", strings.NewReader(`{"host":"outro","port":1,"user":"eu@x.com","to":"eu@x.com"}`))
	if _, err := a.emailSave(r); err == nil || !strings.Contains(err.Error(), "informe a senha") {
		t.Errorf("usou a senha guardada em outro servidor: %v", err)
	}
}
