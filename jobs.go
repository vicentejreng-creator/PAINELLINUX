package main

import (
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"
)

const maxOutput = 256 << 10

// job é uma tarefa demorada (baixar imagem, instalar app, formatar disco).
type job struct {
	mu      sync.Mutex
	id      string
	title   string
	state   string // running, ok, error
	err     string
	out     []byte
	started time.Time
}

func (j *job) Write(p []byte) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.out = append(j.out, p...)
	if len(j.out) > maxOutput {
		j.out = append([]byte("(início cortado)\n"), j.out[len(j.out)-maxOutput/2:]...)
	}
	return len(p), nil
}

func (j *job) logf(format string, a ...any) { fmt.Fprintf(j, format+"\n", a...) }

// run executa um comando e envia a saída para a tarefa.
func (j *job) run(name string, args ...string) error {
	j.logf("$ %s %s", name, strings.Join(args, " "))
	c := exec.Command(name, args...)
	c.Env = append(os.Environ(), "LC_ALL=C.UTF-8", "COMPOSE_PROGRESS=plain", "COMPOSE_ANSI=never")
	c.Stdout, c.Stderr = j, j
	if err := c.Run(); err != nil {
		return fmt.Errorf("%s falhou: %w", name, err)
	}
	return nil
}

type jobs struct {
	mu sync.Mutex
	m  map[string]*job
}

func newJobs() *jobs { return &jobs{m: map[string]*job{}} }

func (js *jobs) start(title string, fn func(*job) error) map[string]string {
	j := &job{id: rand.Text(), title: title, state: "running", started: time.Now()}
	js.mu.Lock()
	for id, old := range js.m {
		old.mu.Lock()
		if old.state != "running" && time.Since(old.started) > time.Hour {
			delete(js.m, id)
		}
		old.mu.Unlock()
	}
	js.m[j.id] = j
	js.mu.Unlock()
	go func() {
		err := fn(j)
		j.mu.Lock()
		defer j.mu.Unlock()
		j.state = "ok"
		if err != nil {
			j.state, j.err = "error", err.Error()
		}
	}()
	return map[string]string{"job": j.id}
}

// running lista os títulos das tarefas em andamento.
func (js *jobs) running() []string {
	js.mu.Lock()
	defer js.mu.Unlock()
	out := []string{}
	for _, j := range js.m {
		j.mu.Lock()
		if j.state == "running" {
			out = append(out, j.title)
		}
		j.mu.Unlock()
	}
	slices.Sort(out)
	return out
}

func (js *jobs) get(r *http.Request) (any, error) {
	js.mu.Lock()
	j := js.m[r.PathValue("id")]
	js.mu.Unlock()
	if j == nil {
		return nil, &httpError{404, "tarefa não encontrada (o painel pode ter reiniciado)"}
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	return map[string]string{"title": j.title, "state": j.state, "error": j.err, "output": string(j.out)}, nil
}

// command executa um comando curto e devolve a saída, com o erro legível.
func command(name string, args ...string) (string, error) {
	c := exec.Command(name, args...)
	c.Env = append(os.Environ(), "LC_ALL=C.UTF-8")
	out, err := c.CombinedOutput()
	s := strings.TrimSpace(string(out))
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return s, fmt.Errorf("o programa %s não está instalado", name)
		}
		return s, fmt.Errorf("%s: %s (%w)", name, s, err)
	}
	return s, nil
}
