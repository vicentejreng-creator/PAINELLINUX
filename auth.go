package main

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	hashIter    = 600_000
	sessionLife = 7 * 24 * time.Hour
	maxFails    = 5
	failWindow  = 5 * time.Minute
)

type credentials struct {
	User string `json:"user"`
	Salt []byte `json:"salt"`
	Hash []byte `json:"hash"`
	Iter int    `json:"iter"`
}

type fails struct {
	n     int
	first time.Time
}

type auth struct {
	mu       sync.Mutex
	hashMu   sync.Mutex // um cálculo de hash por vez, para o login não esgotar a CPU
	dir      string
	cred     *credentials
	code     string
	sessions map[[32]byte]time.Time
	fails    map[string]*fails
}

func newAuth(dir string) (*auth, error) {
	a := &auth{dir: dir, sessions: map[[32]byte]time.Time{}, fails: map[string]*fails{}}
	b, err := os.ReadFile(filepath.Join(dir, "auth.json"))
	switch {
	case err == nil:
		a.cred = &credentials{}
		if err := json.Unmarshal(b, a.cred); err != nil {
			return nil, err
		}
		return a, nil
	case !errors.Is(err, fs.ErrNotExist):
		return nil, err
	}
	// Sem senha ainda: só quem lê o código no servidor pode criar a conta.
	raw := strings.ToUpper(rand.Text())
	a.code = raw[:4] + "-" + raw[4:8] + "-" + raw[8:12]
	if err := os.WriteFile(filepath.Join(dir, "setup-code"), []byte(a.code), 0o600); err != nil {
		return nil, err
	}
	log.Print("primeiro acesso: veja o código com 'sudo painel-linux codigo'")
	return a, nil
}

func (a *auth) configured() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cred != nil
}

func (a *auth) hash(pw string, salt []byte, iter int) []byte {
	a.hashMu.Lock()
	defer a.hashMu.Unlock()
	h, err := pbkdf2.Key(sha256.New, pw, salt, iter, 32)
	if err != nil {
		panic(err)
	}
	return h
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// attempt conta a tentativa antes de verificá-la, para que pedidos simultâneos
// não passem do limite.
func (a *auth) attempt(ip string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	for k, f := range a.fails {
		if now.Sub(f.first) > failWindow {
			delete(a.fails, k)
		}
	}
	f := a.fails[ip]
	if f == nil {
		f = &fails{first: now}
		a.fails[ip] = f
	}
	if f.n >= maxFails {
		return &httpError{429, "muitas tentativas, aguarde 5 minutos"}
	}
	f.n++
	return nil
}

func (a *auth) success(ip string) {
	a.mu.Lock()
	delete(a.fails, ip)
	a.mu.Unlock()
}

func (a *auth) newSession() string {
	b := make([]byte, 32)
	rand.Read(b)
	tok := base64.RawURLEncoding.EncodeToString(b)
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	for k, exp := range a.sessions {
		if now.After(exp) {
			delete(a.sessions, k)
		}
	}
	a.sessions[sha256.Sum256([]byte(tok))] = now.Add(sessionLife)
	return tok
}

func bearer(r *http.Request) string {
	t, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return ""
	}
	return t
}

func (a *auth) valid(r *http.Request) bool {
	t := bearer(r)
	if t == "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	exp, ok := a.sessions[sha256.Sum256([]byte(t))]
	return ok && time.Now().Before(exp)
}

func checkNew(user, pw string) error {
	if user == "" || len(user) > 64 {
		return bad("informe um nome de usuário")
	}
	if len([]rune(pw)) < 8 {
		return bad("a senha precisa ter pelo menos 8 caracteres")
	}
	if len(pw) > 256 {
		return bad("senha longa demais")
	}
	return nil
}

func (a *auth) save(user, pw string, firstTime bool) error {
	salt := make([]byte, 16)
	rand.Read(salt)
	c := &credentials{User: user, Salt: salt, Iter: hashIter}
	c.Hash = a.hash(pw, salt, hashIter)
	b, _ := json.Marshal(c)
	a.mu.Lock()
	defer a.mu.Unlock()
	if firstTime && a.cred != nil {
		return &httpError{409, "o painel já foi configurado"}
	}
	if err := writeAtomic(filepath.Join(a.dir, "auth.json"), b, 0o600); err != nil {
		return err
	}
	a.cred = c
	a.code = ""
	a.sessions = map[[32]byte]time.Time{}
	os.Remove(filepath.Join(a.dir, "setup-code"))
	return nil
}

func (a *auth) setup(r *http.Request) (any, error) {
	var in struct{ Code, User, Password string }
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if a.configured() {
		return nil, &httpError{409, "o painel já foi configurado"}
	}
	in.User = strings.TrimSpace(in.User)
	if err := checkNew(in.User, in.Password); err != nil {
		return nil, err
	}
	if err := a.attempt(clientIP(r)); err != nil {
		return nil, err
	}
	norm := func(s string) string {
		return strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(s))
	}
	a.mu.Lock()
	want := norm(a.code)
	a.mu.Unlock()
	if want == "" || subtle.ConstantTimeCompare([]byte(norm(in.Code)), []byte(want)) != 1 {
		return nil, &httpError{403, "código de instalação incorreto"}
	}
	if err := a.save(in.User, in.Password, true); err != nil {
		return nil, err
	}
	a.success(clientIP(r))
	return map[string]string{"token": a.newSession()}, nil
}

func (a *auth) check(user, pw string) bool {
	a.mu.Lock()
	c := a.cred
	a.mu.Unlock()
	if c == nil || len(pw) > 256 {
		return false
	}
	okPw := subtle.ConstantTimeCompare(a.hash(pw, c.Salt, c.Iter), c.Hash) == 1
	okUser := subtle.ConstantTimeCompare([]byte(user), []byte(c.User)) == 1
	return okPw && okUser
}

func (a *auth) login(r *http.Request) (any, error) {
	var in struct{ User, Password string }
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if err := a.attempt(clientIP(r)); err != nil {
		return nil, err
	}
	if !a.check(strings.TrimSpace(in.User), in.Password) {
		return nil, &httpError{403, "usuário ou senha incorretos"}
	}
	a.success(clientIP(r))
	return map[string]string{"token": a.newSession()}, nil
}

func (a *auth) logout(r *http.Request) (any, error) {
	a.mu.Lock()
	delete(a.sessions, sha256.Sum256([]byte(bearer(r))))
	a.mu.Unlock()
	return nil, nil
}

func (a *auth) changePassword(r *http.Request) (any, error) {
	var in struct{ Current, Password string }
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	a.mu.Lock()
	user := a.cred.User
	a.mu.Unlock()
	if err := checkNew(user, in.Password); err != nil {
		return nil, err
	}
	if err := a.attempt(clientIP(r)); err != nil {
		return nil, err
	}
	if !a.check(user, in.Current) {
		return nil, &httpError{403, "senha atual incorreta"}
	}
	a.success(clientIP(r))
	if err := a.save(user, in.Password, false); err != nil {
		return nil, err
	}
	return map[string]string{"token": a.newSession()}, nil
}

// writeAtomic grava em arquivo temporário e renomeia, para nunca deixar um
// arquivo pela metade se a máquina desligar.
func writeAtomic(path string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".painel-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
