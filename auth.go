package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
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
	sessionLife = 7 * 24 * time.Hour
	maxFails    = 5
	failWindow  = 5 * time.Minute
	userCache   = 5 * time.Minute
)

type fails struct {
	n     int
	first time.Time
}

type session struct {
	name   string
	secret [32]byte
	exp    time.Time
}

type cachedUser struct {
	u     *linuxUser
	stamp string
	at    time.Time
}

// auth controla o acesso com as contas do próprio Linux. As sessões ficam só na
// memória: reiniciar o painel desconecta todo mundo.
type auth struct {
	mu       sync.Mutex
	checkMu  sync.Mutex // uma senha por vez, para o login não esgotar a CPU
	sessions map[[32]byte]session
	fails    map[string]*fails

	userMu sync.Mutex
	users  map[string]cachedUser
	// Trocados nos testes.
	lookup   func(name string) (*linuxUser, error)
	password func(name, pw string) (bool, error)
}

func newAuth() *auth {
	return &auth{sessions: map[[32]byte]session{}, fails: map[string]*fails{}, users: map[string]cachedUser{},
		password: checkPassword,
		lookup: func(name string) (*linuxUser, error) {
			u, err := lookupLinuxUser(name)
			if err == nil {
				err = u.canLogin()
			}
			return u, err
		}}
}

// account devolve a conta com os direitos atuais. Uma mudança de senha, grupo ou
// sudo vale no próximo pedido, porque altera o accountStamp.
func (a *auth) account(name string) (*linuxUser, error) {
	a.userMu.Lock()
	defer a.userMu.Unlock()
	stamp := accountStamp()
	if c, ok := a.users[name]; ok && c.stamp == stamp && time.Since(c.at) < userCache {
		return c.u, nil
	}
	delete(a.users, name)
	u, err := a.lookup(name)
	if err != nil {
		return nil, err
	}
	a.users[name] = cachedUser{u, stamp, time.Now()}
	return u, nil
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

// success desconta só esta tentativa. Zerar a conta deixaria alguém com uma
// senha válida testar as dos outros usuários sem limite.
func (a *auth) success(ip string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if f := a.fails[ip]; f != nil && f.n > 0 {
		f.n--
	}
}

func (a *auth) newSession(u *linuxUser) string {
	b := make([]byte, 32)
	rand.Read(b)
	tok := base64.RawURLEncoding.EncodeToString(b)
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	for k, s := range a.sessions {
		if now.After(s.exp) {
			delete(a.sessions, k)
		}
	}
	a.sessions[sha256.Sum256([]byte(tok))] = session{u.Name, u.secret, now.Add(sessionLife)}
	return tok
}

func sessionKey(r *http.Request) [32]byte {
	t, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return sha256.Sum256([]byte(t))
}

// user devolve a conta Linux dona da sessão, ou nil se a sessão não vale mais.
func (a *auth) user(r *http.Request) *linuxUser { return a.sessionUser(sessionKey(r)) }

func (a *auth) sessionUser(key [32]byte) *linuxUser {
	a.mu.Lock()
	s, ok := a.sessions[key]
	a.mu.Unlock()
	if !ok || time.Now().After(s.exp) {
		return nil
	}
	u, err := a.account(s.name)
	if err != nil || u.secret != s.secret {
		return nil
	}
	return u
}

func (a *auth) login(r *http.Request) (any, error) {
	var in struct{ User, Password string }
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if err := a.attempt(clientIP(r)); err != nil {
		return nil, err
	}
	name := strings.TrimSpace(in.User)
	ok := false
	if reUser.MatchString(name) {
		var err error
		a.checkMu.Lock()
		ok, err = a.password(name, in.Password)
		a.checkMu.Unlock()
		if err != nil {
			return nil, err
		}
	}
	if !ok {
		log.Printf("login recusado para %q de %s", name, clientIP(r))
		return nil, &httpError{403, "usuário ou senha incorretos"}
	}
	u, err := a.account(name)
	if errors.Is(err, errNoUser) {
		return nil, &httpError{403, "usuário ou senha incorretos"}
	}
	if err != nil {
		return nil, err
	}
	a.success(clientIP(r))
	log.Printf("login de %s de %s", name, clientIP(r))
	return map[string]string{"token": a.newSession(u)}, nil
}

func (a *auth) logout(r *http.Request) (any, error) {
	a.mu.Lock()
	delete(a.sessions, sessionKey(r))
	a.mu.Unlock()
	return nil, nil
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
