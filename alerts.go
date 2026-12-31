package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Tipos de aviso que a pessoa pode ligar e desligar.
const (
	alertSpace  = "space"  // disco enchendo
	alertHealth = "health" // disco com sinais de defeito
	alertApps   = "apps"   // aplicativo parado
	alertBackup = "backup" // backup automático falhou
)

var alertKinds = []string{alertSpace, alertHealth, alertApps, alertBackup}

const (
	maxQueue   = 50
	maxHistory = 30
	queueLife  = 3 * 24 * time.Hour // depois disso, um aviso atrasado só confunde
)

type alertConfig struct {
	On       bool            `json:"on"`
	Kinds    map[string]bool `json:"kinds"`
	Limit    int             `json:"limit"` // ocupação do disco que gera aviso, em %
	Telegram *telegramConf   `json:"telegram,omitempty"`
	Email    *emailConf      `json:"email,omitempty"`
}

// activeProblem é um problema já avisado: serve para não repetir a mensagem, nem
// depois de reiniciar o painel, e para avisar quando ele terminar.
type activeProblem struct {
	Kind  string `json:"kind"`
	Level int    `json:"level"`
	Done  string `json:"done,omitempty"` // mensagem de quando se resolve; vazia não avisa
}

type queued struct {
	ID      string    `json:"id"`
	Channel string    `json:"channel"`
	Title   string    `json:"title"`
	Text    string    `json:"text"`
	At      time.Time `json:"at"`
	tries   int
	next    time.Time
}

type alertEntry struct {
	Title string    `json:"title"`
	Text  string    `json:"text"`
	At    time.Time `json:"at"`
}

type alertState struct {
	Config  alertConfig              `json:"config"`
	Active  map[string]activeProblem `json:"active"`
	Queue   []queued                 `json:"queue"`
	History []alertEntry             `json:"history"`
}

// alerts decide o que avisar e entrega as mensagens. O arquivo guarda o código do
// robô e a senha do e-mail, por isso só o root pode ler; eles nunca voltam à tela.
type alerts struct {
	mu      sync.Mutex
	file    string
	st      alertState
	errs    map[string]string // último erro de envio de cada canal
	wake    chan struct{}
	recheck func() // confere tudo de novo quando a configuração muda

	host     func() string
	telegram *telegram
	email    *mailer
	noHealth func() []string // discos que não informam a saúde
}

func newAlerts(dataDir string, host func() string) *alerts {
	a := &alerts{file: filepath.Join(dataDir, "alerts.json"), errs: map[string]string{}, wake: make(chan struct{}, 1),
		host: host, telegram: newTelegram(), email: &mailer{}}
	b, err := os.ReadFile(a.file)
	if err == nil {
		err = json.Unmarshal(b, &a.st)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("avisos: não consegui ler %s: %v", a.file, err)
		_ = os.Rename(a.file, a.file+".danificado")
		a.st = alertState{}
	}
	c := &a.st.Config
	if c.Kinds == nil {
		c.On, c.Kinds = true, map[string]bool{}
		for _, k := range alertKinds {
			c.Kinds[k] = true
		}
	}
	if c.Limit == 0 {
		c.Limit = 90
	}
	if a.st.Active == nil {
		a.st.Active = map[string]activeProblem{}
	}
	return a
}

// save grava o estado; chamar com a trava.
func (a *alerts) save() error {
	b, err := json.MarshalIndent(a.st, "", " ")
	if err == nil {
		err = writeAtomic(a.file, b, 0o600)
	}
	if err != nil {
		log.Printf("avisos: não consegui gravar: %v", err)
	}
	return err
}

func (c *alertConfig) channels() (out []string) {
	if c.Telegram != nil {
		out = append(out, "telegram")
	}
	if c.Email != nil {
		out = append(out, "email")
	}
	return
}

func (c *alertConfig) wants(kind string) bool {
	return c.On && c.Kinds[kind] && len(c.channels()) > 0
}

// enqueue põe a mensagem na fila de cada canal; chamar com a trava.
func (a *alerts) enqueue(title, text string) {
	now := time.Now()
	for _, ch := range a.st.Config.channels() {
		a.st.Queue = append(a.st.Queue, queued{ID: newID(), Channel: ch, Title: title, Text: text, At: now})
	}
	if n := len(a.st.Queue); n > maxQueue {
		a.st.Queue = slices.Clone(a.st.Queue[n-maxQueue:])
	}
	a.st.History = append([]alertEntry{{title, text, now}}, a.st.History...)
	a.st.History = a.st.History[:min(len(a.st.History), maxHistory)]
	log.Printf("aviso: %s", title)
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

// notify manda um aviso avulso, se a pessoa quiser esse tipo. Não espera o envio.
func (a *alerts) notify(kind, title, text string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.st.Config.wants(kind) {
		a.enqueue(title, text)
		_ = a.save()
	}
}

type problem struct {
	Key         string
	Level       int // avisa de novo só quando aumenta
	Title, Text string
	Done        string
}

// findings é o resultado de uma conferência. O que não aparece em nenhuma lista
// (um HD desconectado, por exemplo) continua como estava.
type findings struct {
	bad    []problem
	ok     []string // conferido e sem problema: avisa que se resolveu
	forget []string // deixou de importar: esquece sem avisar
}

func (a *alerts) report(kind string, f findings) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.st.Config.wants(kind) {
		return
	}
	changed := false
	for _, p := range f.bad {
		if old, known := a.st.Active[p.Key]; known && old.Level >= p.Level {
			continue
		}
		a.st.Active[p.Key] = activeProblem{Kind: kind, Level: p.Level, Done: p.Done}
		a.enqueue(p.Title, p.Text)
		changed = true
	}
	for i, k := range slices.Concat(f.ok, f.forget) {
		p, known := a.st.Active[k]
		if !known {
			continue
		}
		delete(a.st.Active, k)
		if i < len(f.ok) && p.Done != "" {
			a.enqueue("Resolvido", p.Done)
		}
		changed = true
	}
	if changed {
		_ = a.save()
	}
}

func (a *alerts) isActive(key string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, ok := a.st.Active[key]
	return ok
}

func (a *alerts) limit() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.st.Config.Limit
}

// ---- entrega ----

func (a *alerts) deliver(c alertConfig, channel, title, text string) error {
	host := a.host()
	switch {
	case channel == "telegram" && c.Telegram != nil:
		return a.telegram.send(*c.Telegram, title+"\n\n"+text+"\n\nServidor: "+host)
	case channel == "email" && c.Email != nil:
		return a.email.send(*c.Email, "["+host+"] "+title, text+"\n\nServidor: "+host+"\nEnviado pelo Painel Linux. Para escolher os avisos, abra o painel em Ajustes, Avisos.")
	}
	return bad("este meio de envio não está configurado")
}

func retryIn(tries int) time.Duration {
	return min(30*time.Second<<min(tries, 6), 15*time.Minute)
}

// flush tenta entregar o que está na fila. Sem internet, os avisos esperam.
func (a *alerts) flush(now time.Time) {
	a.mu.Lock()
	todo := slices.Clone(a.st.Queue)
	a.mu.Unlock()
	blocked := map[string]bool{} // mantém a ordem dentro de cada canal
	for _, q := range todo {
		if blocked[q.Channel] {
			continue
		}
		if q.next.After(now) {
			blocked[q.Channel] = true
			continue
		}
		a.mu.Lock()
		c := a.st.Config
		live := slices.ContainsFunc(a.st.Queue, func(x queued) bool { return x.ID == q.ID })
		a.mu.Unlock()
		if !live { // a pessoa desligou os avisos nesse meio tempo
			continue
		}
		expired := now.Sub(q.At) > queueLife
		var err error
		if !expired {
			text := q.Text
			if now.Sub(q.At) > 10*time.Minute {
				text += "\n\nAconteceu em " + q.At.Local().Format("02/01 às 15:04") + "; só agora consegui enviar."
			}
			err = a.deliver(c, q.Channel, q.Title, text)
		}
		a.mu.Lock()
		i := slices.IndexFunc(a.st.Queue, func(x queued) bool { return x.ID == q.ID })
		if err != nil {
			blocked[q.Channel] = true
			a.errs[q.Channel] = err.Error()
			log.Printf("avisos: envio por %s falhou: %v", q.Channel, err)
			if i >= 0 {
				a.st.Queue[i].tries++
				a.st.Queue[i].next = now.Add(retryIn(q.tries))
			}
		} else {
			if !expired {
				delete(a.errs, q.Channel)
			}
			if i >= 0 {
				a.st.Queue = slices.Delete(a.st.Queue, i, i+1)
				_ = a.save()
			}
		}
		a.mu.Unlock()
	}
}

func (a *alerts) run() {
	t := time.NewTicker(15 * time.Second)
	for {
		a.flush(time.Now())
		select {
		case <-a.wake:
		case <-t.C:
		}
	}
}

// ---- tela ----

func (a *alerts) view(*http.Request) (any, error) {
	_, err := exec.LookPath("smartctl")
	smart, noHealth := err == nil, []string{}
	if a.noHealth != nil {
		noHealth = append(noHealth, a.noHealth()...)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	c := a.st.Config
	out := map[string]any{"on": c.On, "kinds": c.Kinds, "limit": c.Limit, "noHealth": noHealth, "smart": smart,
		"history": append([]alertEntry{}, a.st.History...), "waiting": len(a.st.Queue), "telegram": nil, "email": nil}
	if t := c.Telegram; t != nil {
		out["telegram"] = map[string]string{"bot": t.Bot, "chat": t.Name, "error": a.errs["telegram"]}
	}
	if e := c.Email; e != nil {
		out["email"] = map[string]any{"host": e.Host, "port": e.Port, "user": e.User, "to": e.To, "error": a.errs["email"]}
	}
	// O mapa é copiado porque a resposta é escrita depois de soltar a trava.
	kinds := map[string]bool{}
	for _, k := range alertKinds {
		kinds[k] = c.Kinds[k]
	}
	out["kinds"] = kinds
	return out, nil
}

// change altera a configuração, grava e confere tudo de novo: um problema que já
// existe precisa ser avisado assim que a pessoa liga os avisos.
func (a *alerts) change(fn func(c *alertConfig)) error {
	a.mu.Lock()
	old, kinds := a.st.Config, map[string]bool{}
	for k, v := range old.Kinds {
		kinds[k] = v
	}
	next := old
	next.Kinds = kinds
	fn(&next)
	a.st.Config = next
	if err := a.save(); err != nil {
		a.st.Config = old
		a.mu.Unlock()
		return errors.New("não consegui gravar a configuração dos avisos")
	}
	for k, p := range a.st.Active {
		if !next.wants(p.Kind) {
			delete(a.st.Active, k)
		}
	}
	chs := next.channels()
	a.st.Queue = slices.DeleteFunc(a.st.Queue, func(q queued) bool { return !next.On || !slices.Contains(chs, q.Channel) })
	err := a.save()
	a.mu.Unlock()
	if a.recheck != nil {
		go a.recheck()
	}
	return err
}

func (a *alerts) set(r *http.Request) (any, error) {
	var in struct {
		On    bool
		Kinds map[string]bool
		Limit int
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if in.Limit < 50 || in.Limit > 99 {
		return nil, bad("escolha um limite entre 50 e 99 por cento")
	}
	return nil, a.change(func(c *alertConfig) {
		c.On, c.Limit = in.On, in.Limit
		for _, k := range alertKinds {
			c.Kinds[k] = in.Kinds[k]
		}
	})
}

func (a *alerts) config() alertConfig {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.st.Config
}

const helloTitle, helloText = "Avisos do servidor", "Funcionou! É por aqui que o servidor vai avisar quando algo precisar da sua atenção."

func (a *alerts) test(r *http.Request) (any, error) {
	ch := r.PathValue("channel")
	err := a.deliver(a.config(), ch, helloTitle, helloText)
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil {
		a.errs[ch] = err.Error()
		return nil, asBad(err)
	}
	delete(a.errs, ch)
	return nil, nil
}

func (a *alerts) disconnect(r *http.Request) (any, error) {
	ch := r.PathValue("channel")
	if ch != "telegram" && ch != "email" {
		return nil, bad("meio de envio desconhecido")
	}
	err := a.change(func(c *alertConfig) {
		if ch == "telegram" {
			c.Telegram = nil
		} else {
			c.Email = nil
		}
	})
	a.clearErr(ch)
	return nil, err
}

func (a *alerts) clearErr(ch string) {
	a.mu.Lock()
	delete(a.errs, ch)
	a.mu.Unlock()
}

// asBad mostra a falha de envio como erro de quem preencheu, e não do painel.
func asBad(err error) error {
	var he *httpError
	if errors.As(err, &he) {
		return err
	}
	return bad("%s", err.Error())
}

// telegramStart confere o código do robô e o guarda até a pessoa escolher a conversa.
func (a *alerts) telegramStart(r *http.Request) (any, error) {
	var in struct{ Token string }
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	bot, err := a.telegram.start(strings.TrimSpace(in.Token))
	if err != nil {
		return nil, asBad(err)
	}
	return map[string]string{"bot": bot}, nil
}

func (a *alerts) telegramChats(*http.Request) (any, error) {
	cs, err := a.telegram.chats()
	if err != nil {
		return nil, asBad(err)
	}
	return cs, nil
}

func (a *alerts) telegramFinish(r *http.Request) (any, error) {
	var in struct{ Chat int64 }
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	conf, err := a.telegram.choose(in.Chat)
	if err != nil {
		return nil, asBad(err)
	}
	if err := a.telegram.send(conf, helloTitle+"\n\n"+helloText+"\n\nServidor: "+a.host()); err != nil {
		return nil, asBad(err)
	}
	a.clearErr("telegram")
	return nil, a.change(func(c *alertConfig) { c.Telegram = &conf })
}

func (a *alerts) emailSave(r *http.Request) (any, error) {
	var in emailConf
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	in.Host, in.User, in.To = strings.TrimSpace(in.Host), strings.TrimSpace(in.User), strings.TrimSpace(in.To)
	// Sem senha nova, vale a gravada, mas só para a mesma conta no mesmo servidor.
	if old := a.config().Email; in.Password == "" && old != nil && old.Host == in.Host && old.User == in.User {
		in.Password = old.Password
	}
	if err := in.check(); err != nil {
		return nil, err
	}
	host := a.host()
	if err := a.email.send(in, "["+host+"] "+helloTitle, helloText+"\n\nServidor: "+host); err != nil {
		return nil, asBad(err)
	}
	a.clearErr("email")
	return nil, a.change(func(c *alertConfig) { c.Email = &in })
}
