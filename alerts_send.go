package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

func newID() string { return rand.Text() }

// ---- Telegram ----

type telegramConf struct {
	Token string `json:"token"`
	Bot   string `json:"bot"`
	Chat  int64  `json:"chat"`
	Name  string `json:"name"` // quem recebe
}

type telegram struct {
	base string
	hc   *http.Client

	mu    sync.Mutex
	token string // robô à espera da escolha da conversa
	bot   string
	found map[int64]string
}

func newTelegram() *telegram {
	return &telegram{base: env("PAINEL_TELEGRAM_API", "https://api.telegram.org"), hc: &http.Client{Timeout: 20 * time.Second}}
}

type telegramError struct{ code int }

func (e *telegramError) Error() string {
	switch e.code {
	case 401, 404:
		return "o Telegram não reconheceu o código do robô; copie de novo no BotFather"
	case 403:
		return "o robô não pode escrever nessa conversa; abra o robô no Telegram e toque em Iniciar"
	case 400:
		return "o Telegram não encontrou a conversa; conecte de novo"
	case 409:
		return "esse robô já é usado por outro programa; crie um robô novo só para o painel"
	case 429:
		return "o Telegram pediu para esperar um pouco; tente de novo em alguns minutos"
	}
	return fmt.Sprintf("o Telegram respondeu com erro %d", e.code)
}

func (t *telegram) call(token, method string, in, out any) error {
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	res, err := t.hc.Post(t.base+"/bot"+token+"/"+method, "application/json", bytes.NewReader(b))
	if err != nil {
		// O erro original traz o endereço completo, com o código do robô dentro.
		return errors.New("não consegui falar com o Telegram; confira a internet do servidor")
	}
	defer res.Body.Close()
	var v struct {
		OK     bool
		Code   int `json:"error_code"`
		Result json.RawMessage
	}
	if json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&v) != nil {
		return &telegramError{res.StatusCode}
	}
	if !v.OK {
		return &telegramError{v.Code}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(v.Result, out)
}

func (t *telegram) send(c telegramConf, text string) error {
	if r := []rune(text); len(r) > 4000 { // o limite do Telegram é 4096
		text = string(r[:4000]) + "…"
	}
	return t.call(c.Token, "sendMessage", map[string]any{"chat_id": c.Chat, "text": text,
		"link_preview_options": map[string]bool{"is_disabled": true}}, nil)
}

var reBotToken = regexp.MustCompile(`^[0-9]{5,20}:[A-Za-z0-9_-]{20,100}$`)

func (t *telegram) start(token string) (string, error) {
	if !reBotToken.MatchString(token) {
		return "", bad("esse código não parece completo; ele tem números, dois-pontos e muitas letras")
	}
	var me struct{ Username string }
	if err := t.call(token, "getMe", struct{}{}, &me); err != nil {
		return "", err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.token, t.bot, t.found = token, me.Username, map[int64]string{}
	return me.Username, nil
}

type telegramChat struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// chats lista quem já escreveu para o robô. Qualquer pessoa pode achar um robô no
// Telegram, por isso quem está no painel confirma o nome antes de ligar os avisos.
func (t *telegram) chats() ([]telegramChat, error) {
	t.mu.Lock()
	token := t.token
	t.mu.Unlock()
	if token == "" {
		return nil, bad("informe de novo o código do robô")
	}
	var ups []struct {
		Message *struct {
			Chat struct {
				ID                    int64
				Type, Title, Username string
				FirstName             string `json:"first_name"`
				LastName              string `json:"last_name"`
			}
		}
	}
	if err := t.call(token, "getUpdates", map[string]any{"offset": -50, "timeout": 0, "allowed_updates": []string{"message"}}, &ups); err != nil {
		return nil, err
	}
	out := []telegramChat{}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.token != token {
		return out, nil
	}
	seen := map[int64]bool{}
	for i := len(ups) - 1; i >= 0; i-- {
		if ups[i].Message == nil {
			continue
		}
		c := ups[i].Message.Chat
		if seen[c.ID] {
			continue
		}
		seen[c.ID] = true
		name := strings.TrimSpace(c.FirstName + " " + c.LastName)
		if c.Title != "" {
			name = "grupo " + c.Title
		} else if c.Username != "" {
			name = strings.TrimSpace(name + " (@" + c.Username + ")")
		}
		t.found[c.ID] = name
		out = append(out, telegramChat{c.ID, name})
	}
	return out, nil
}

func (t *telegram) choose(id int64) (telegramConf, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	name, ok := t.found[id]
	if !ok || t.token == "" {
		return telegramConf{}, bad("informe de novo o código do robô")
	}
	return telegramConf{Token: t.token, Bot: t.bot, Chat: id, Name: name}, nil
}

// ---- e-mail ----

type emailConf struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	User     string `json:"user"`
	Password string `json:"password"`
	To       string `json:"to"`
}

type mailer struct {
	roots *x509.CertPool // só para testes
}

var reHost = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,250}[A-Za-z0-9])?$`)

func plainAddress(s string) bool {
	a, err := mail.ParseAddress(s)
	return err == nil && a.Address == s && !strings.ContainsAny(s, "\r\n<> ")
}

func (c *emailConf) check() error {
	switch {
	case !reHost.MatchString(c.Host) || c.Port < 1 || c.Port > 65535:
		return bad("confira o servidor de envio e a porta")
	case !plainAddress(c.User):
		return bad("confira o e-mail que envia os avisos")
	case !plainAddress(c.To):
		return bad("confira o e-mail que recebe os avisos")
	case c.Password == "":
		return bad("informe a senha de app do e-mail")
	}
	// O Google mostra a senha de app em grupos separados por espaço.
	if c.Host == "smtp.gmail.com" {
		c.Password = strings.Join(strings.Fields(c.Password), "")
	}
	return nil
}

func (m *mailer) send(c emailConf, subject, text string) error {
	addr := net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("não consegui falar com %s; confira o endereço e a internet do servidor", addr)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(40 * time.Second))
	conf := &tls.Config{ServerName: c.Host, RootCAs: m.roots}
	if c.Port == 465 { // aqui a conexão já começa protegida
		conn = tls.Client(conn, conf)
	}
	cl, err := smtp.NewClient(conn, c.Host)
	if err != nil {
		return fmt.Errorf("o servidor de e-mail não respondeu como esperado: %w", err)
	}
	if c.Port != 465 {
		// Sem proteção, a senha passaria aberta pela internet.
		if ok, _ := cl.Extension("STARTTLS"); !ok {
			return errors.New("esse servidor de e-mail não oferece conexão protegida nessa porta")
		}
		if err := cl.StartTLS(conf); err != nil {
			return fmt.Errorf("a conexão protegida com o servidor de e-mail falhou: %w", err)
		}
	}
	if err := cl.Auth(smtp.PlainAuth("", c.User, c.Password, c.Host)); err != nil {
		var te *textproto.Error
		if errors.As(err, &te) && (te.Code == 535 || te.Code == 534) {
			return errors.New("o provedor de e-mail recusou a senha; use uma senha de app, e não a senha normal da conta")
		}
		return fmt.Errorf("não consegui entrar na conta de e-mail: %w", err)
	}
	if err := cl.Mail(c.User); err != nil {
		return fmt.Errorf("o provedor recusou o envio: %w", err)
	}
	if err := cl.Rcpt(c.To); err != nil {
		return fmt.Errorf("o provedor recusou o endereço de destino: %w", err)
	}
	w, err := cl.Data()
	if err == nil {
		_, err = w.Write(message(c, subject, text, time.Now()))
	}
	if err == nil {
		err = w.Close()
	}
	if err != nil {
		return fmt.Errorf("o provedor recusou a mensagem: %w", err)
	}
	_ = cl.Quit() // a mensagem já foi aceita
	return nil
}

func message(c emailConf, subject, text string, now time.Time) []byte {
	var b bytes.Buffer
	from := mail.Address{Name: "Painel Linux", Address: c.User}
	head := func(k, v string) { fmt.Fprintf(&b, "%s: %s\r\n", k, v) }
	head("From", from.String())
	head("To", (&mail.Address{Address: c.To}).String())
	head("Subject", mime.QEncoding.Encode("utf-8", strings.Join(strings.Fields(subject), " ")))
	head("Date", now.Format(time.RFC1123Z))
	domain := c.User[strings.LastIndex(c.User, "@")+1:]
	head("Message-ID", "<"+newID()+"@"+domain+">")
	head("Auto-Submitted", "auto-generated")
	head("MIME-Version", "1.0")
	head("Content-Type", "text/plain; charset=utf-8")
	head("Content-Transfer-Encoding", "base64")
	b.WriteString("\r\n")
	s := base64.StdEncoding.EncodeToString([]byte(strings.ReplaceAll(text, "\n", "\r\n")))
	for len(s) > 76 {
		b.WriteString(s[:76] + "\r\n")
		s = s[76:]
	}
	b.WriteString(s + "\r\n")
	return b.Bytes()
}
