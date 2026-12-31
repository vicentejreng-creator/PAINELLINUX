package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// apps guarda cada aplicativo como uma pasta com um docker-compose.yml comum,
// que continua funcionando na linha de comando sem o painel.
type apps struct {
	dir    string
	jobs   *jobs
	docker *docker
	mu     sync.Mutex
	busy   map[string]bool

	panelPort func() int        // porta do próprio painel
	changed   func(name string) // avisa que a versão em uso pode ter mudado
}

type appMeta struct {
	Title string `json:"title"`
	Icon  string `json:"icon"`
	Color string `json:"color"`
	Port  int    `json:"port"`
	Path  string `json:"path,omitempty"`
	Data  string `json:"data,omitempty"`
	Note  string `json:"note,omitempty"`
}

var reApp = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,40}$`)

func (a *apps) path(name string, file ...string) string {
	return filepath.Join(append([]string{a.dir, name}, file...)...)
}

func (a *apps) exists(name string) bool {
	_, err := os.Stat(a.path(name, "docker-compose.yml"))
	return err == nil
}

func (a *apps) lookup(r *http.Request) (string, error) {
	name := r.PathValue("name")
	if !reApp.MatchString(name) || !a.exists(name) {
		return "", &httpError{404, "aplicativo não encontrado"}
	}
	return name, nil
}

func (a *apps) meta(name string) appMeta {
	m := appMeta{Title: name}
	if b, err := os.ReadFile(a.path(name, "painel.json")); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	return m
}

func (a *apps) lock(name string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.busy[name] {
		return &httpError{409, "já existe uma tarefa em andamento para " + name}
	}
	a.busy[name] = true
	return nil
}

func (a *apps) unlock(name string) {
	a.mu.Lock()
	delete(a.busy, name)
	a.mu.Unlock()
}

// working diz se o painel está instalando, atualizando ou parando o aplicativo.
func (a *apps) working(name string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.busy[name]
}

func (a *apps) any() bool {
	entries, _ := os.ReadDir(a.dir)
	return slices.ContainsFunc(entries, func(e os.DirEntry) bool { return e.IsDir() && a.exists(e.Name()) })
}

func (a *apps) compose(j *job, name string, args ...string) error {
	return j.run("docker", append([]string{"compose", "-p", name, "-f", a.path(name, "docker-compose.yml")}, args...)...)
}

// names lista os aplicativos instalados.
func (a *apps) names() (out []string, err error) {
	entries, err := os.ReadDir(a.dir)
	for _, e := range entries {
		if e.IsDir() && reApp.MatchString(e.Name()) && a.exists(e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out, err
}

func (a *apps) list(*http.Request) (any, error) {
	entries, err := os.ReadDir(a.dir)
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, e := range entries {
		if e.IsDir() && a.exists(e.Name()) {
			a.mu.Lock()
			busy := a.busy[e.Name()]
			a.mu.Unlock()
			out = append(out, map[string]any{"name": e.Name(), "meta": a.meta(e.Name()), "busy": busy})
		}
	}
	return out, nil
}

func (a *apps) get(r *http.Request) (any, error) {
	name, err := a.lookup(r)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(a.path(name, "docker-compose.yml"))
	if err != nil {
		return nil, err
	}
	return map[string]any{"name": name, "meta": a.meta(name), "yaml": string(b), "path": a.path(name)}, nil
}

// published lista as portas TCP que um docker-compose abre no servidor.
func published(name, file string) (out []int) {
	c := exec.Command("docker", "compose", "-p", name, "-f", file, "config", "--format", "json")
	b, err := c.Output() // sem o stderr, que pode trazer avisos
	if err != nil {
		return nil
	}
	return parsePublished(b)
}

func parsePublished(b []byte) (out []int) {
	var cfg struct {
		Services map[string]struct {
			Ports []struct {
				Published any
				Protocol  string
			}
		}
	}
	if json.Unmarshal(b, &cfg) != nil {
		return nil
	}
	for _, s := range cfg.Services {
		for _, p := range s.Ports {
			// O Compose informa a porta como texto; versões antigas, como número.
			if n, err := strconv.Atoi(fmt.Sprint(p.Published)); err == nil && p.Protocol != "udp" {
				out = append(out, n)
			}
		}
	}
	return
}

// using diz qual aplicativo instalado abre essa porta.
func (a *apps) using(port int) string {
	entries, _ := os.ReadDir(a.dir)
	for _, e := range entries {
		if n := e.Name(); e.IsDir() && reApp.MatchString(n) && a.exists(n) && slices.Contains(published(n, a.path(n, "docker-compose.yml")), port) {
			return a.meta(n).Title
		}
	}
	return ""
}

// validate confere o compose num arquivo temporário antes de tocar no atual.
func (a *apps) validate(name, yaml string) error {
	if strings.TrimSpace(yaml) == "" {
		return bad("o docker-compose está vazio")
	}
	tmp, err := os.MkdirTemp(a.dir, ".check-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	f := filepath.Join(tmp, "docker-compose.yml")
	if err := os.WriteFile(f, []byte(yaml), 0o600); err != nil {
		return err
	}
	if out, err := command("docker", "compose", "-p", name, "-f", f, "config", "-q"); err != nil {
		if out == "" {
			return err
		}
		return bad("docker-compose inválido: %s", strings.ReplaceAll(out, tmp+"/", ""))
	}
	if p := a.panelPort(); slices.Contains(published(name, f), p) {
		return &httpError{409, fmt.Sprintf("este aplicativo precisa da porta %d, que é a do próprio painel. Mude a porta do painel em Ajustes e tente de novo", p)}
	}
	return nil
}

func (a *apps) install(r *http.Request) (any, error) {
	var in struct {
		Name string
		YAML string
		Meta appMeta
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if !reApp.MatchString(in.Name) {
		return nil, bad("nome inválido: use letras minúsculas, números, - e _")
	}
	if err := a.lock(in.Name); err != nil {
		return nil, err
	}
	started := false
	defer func() {
		if !started {
			a.unlock(in.Name)
		}
	}()
	if a.exists(in.Name) {
		return nil, &httpError{409, "já existe um aplicativo com o nome " + in.Name}
	}
	// Um projeto compose criado fora do painel com o mesmo nome seria
	// sobrescrito pelo "up", então recusamos.
	cs, err := a.docker.ps(true)
	if err != nil {
		return nil, err
	}
	for _, c := range cs {
		if c.Labels["com.docker.compose.project"] == in.Name {
			return nil, &httpError{409, "já existem containers de outro projeto chamado " + in.Name + "; escolha outro nome"}
		}
	}
	if err := a.validate(in.Name, in.YAML); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(a.path(in.Name), 0o700); err != nil {
		return nil, err
	}
	mb, _ := json.MarshalIndent(in.Meta, "", "  ")
	if err := writeAtomic(a.path(in.Name, "painel.json"), mb, 0o600); err != nil {
		return nil, err
	}
	if err := writeAtomic(a.path(in.Name, "docker-compose.yml"), []byte(in.YAML), 0o600); err != nil {
		return nil, err
	}
	started = true
	return a.jobs.start("Instalar "+in.Name, func(j *job) error {
		defer a.unlock(in.Name)
		return a.compose(j, in.Name, "up", "-d")
	}), nil
}

func (a *apps) edit(r *http.Request) (any, error) {
	name, err := a.lookup(r)
	if err != nil {
		return nil, err
	}
	var in struct{ YAML string }
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if err := a.validate(name, in.YAML); err != nil {
		return nil, err
	}
	if err := a.lock(name); err != nil {
		return nil, err
	}
	file := a.path(name, "docker-compose.yml")
	old, err := os.ReadFile(file)
	if err == nil {
		err = writeAtomic(file+".anterior", old, 0o600)
	}
	if err == nil {
		err = writeAtomic(file, []byte(in.YAML), 0o600)
	}
	if err != nil {
		a.unlock(name)
		return nil, err
	}
	return a.jobs.start("Aplicar alterações em "+name, func(j *job) error {
		defer a.unlock(name)
		if err := a.compose(j, name, "up", "-d", "--remove-orphans"); err != nil {
			return err
		}
		a.changed(name)
		return nil
	}), nil
}

func (a *apps) action(r *http.Request) (any, error) {
	name, err := a.lookup(r)
	if err != nil {
		return nil, err
	}
	var steps [][]string
	switch r.PathValue("action") {
	case "start":
		steps = [][]string{{"up", "-d"}}
	case "stop":
		steps = [][]string{{"stop"}}
	case "restart":
		steps = [][]string{{"restart"}}
	case "update":
		steps = [][]string{{"pull"}, {"up", "-d"}}
	default:
		return nil, bad("ação desconhecida")
	}
	if err := a.lock(name); err != nil {
		return nil, err
	}
	return a.jobs.start(name, func(j *job) error {
		defer a.unlock(name)
		for _, s := range steps {
			if err := a.compose(j, name, s...); err != nil {
				return err
			}
		}
		if len(steps) > 1 { // atualização
			a.changed(name)
		}
		return nil
	}), nil
}

// remove desinstala o app, mas mantém volumes e pastas de dados.
func (a *apps) remove(r *http.Request) (any, error) {
	name, err := a.lookup(r)
	if err != nil {
		return nil, err
	}
	if err := a.lock(name); err != nil {
		return nil, err
	}
	return a.jobs.start("Remover "+name, func(j *job) error {
		defer a.unlock(name)
		if err := a.compose(j, name, "down", "--remove-orphans"); err != nil {
			return err
		}
		// Dados relativos (./dados) ficam nesta pasta: só apagamos os arquivos do painel.
		for _, f := range []string{"docker-compose.yml", "docker-compose.yml.anterior", "painel.json"} {
			if err := os.Remove(a.path(name, f)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("não consegui apagar %s: %w", f, err)
			}
		}
		if os.Remove(a.path(name)) != nil {
			j.logf("Os dados em %s foram mantidos.", a.path(name))
		}
		return nil
	}), nil
}
