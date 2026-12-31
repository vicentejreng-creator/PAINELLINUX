package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultUpdateURL = "https://api.github.com/repos/vicentejreng-creator/painellinux/releases/latest"
	updateEvery      = 12 * time.Hour
	maxPackage       = 100 << 20
	taskUnit         = "painel-linux-atualizacao"
)

// updates procura e aplica versões novas do painel e dos pacotes do sistema.
type updates struct {
	dir    string
	url    string // vazio desliga a busca de versões do painel
	client *http.Client
	jobs   *jobs
	apps   *appUpdates
	power  *power

	checking sync.Mutex // uma busca por vez
	starting sync.Mutex // uma atualização por vez

	mu     sync.Mutex
	panel  panelUpdate
	system systemUpdate
}

type panelUpdate struct {
	Current   string    `json:"current"`
	Latest    string    `json:"latest"`
	Available bool      `json:"available"`
	Notes     string    `json:"notes"`
	Enabled   bool      `json:"enabled"`
	Checked   time.Time `json:"checked,omitzero"`
	Error     string    `json:"error"`

	asset releaseAsset
}

type systemUpdate struct {
	Packages []aptPackage `json:"packages"`
	Security int          `json:"security"`
	Kept     int          `json:"kept"` // retidos pelo apt
	Reboot   bool         `json:"reboot"`
	Checked  time.Time    `json:"checked,omitzero"`
	Error    string       `json:"error"`
}

func newUpdates(dataDir, url string, js *jobs, a *appUpdates) *updates {
	if url == "off" {
		url = ""
	}
	u := &updates{dir: filepath.Join(dataDir, "atualizacao"), url: url, jobs: js, apps: a, client: webClient(10 * time.Minute)}
	u.panel = panelUpdate{Current: version, Enabled: url != ""}
	u.system.Packages = []aptPackage{}
	return u
}

// loop procura sozinho, para o aviso aparecer sem ninguém pedir. Depois de um
// erro, como falta de internet, tenta de novo em uma hora.
func (u *updates) loop() {
	time.Sleep(15 * time.Second)
	for {
		ok := u.refresh()
		if u.apps.refresh() != nil {
			ok = false
		}
		if ok {
			time.Sleep(updateEvery)
		} else {
			time.Sleep(time.Hour)
		}
	}
}

func (u *updates) refresh() bool {
	u.checking.Lock()
	defer u.checking.Unlock()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		u.checkPanel()
	}()
	u.checkSystem()
	wg.Wait()
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.panel.Error == "" && u.system.Error == ""
}

func (u *updates) state(*http.Request) (any, error) {
	reboot := rebootNeeded()
	u.mu.Lock()
	defer u.mu.Unlock()
	sys := u.system
	sys.Reboot = reboot
	return map[string]any{"panel": u.panel, "system": sys, "task": u.task()}, nil
}

func (u *updates) check(r *http.Request) (any, error) {
	if u.task().State == "running" {
		return nil, &httpError{409, "há uma atualização em andamento"}
	}
	u.refresh()
	return u.state(r)
}

// ---- painel ----

type releaseAsset struct {
	Name   string `json:"name"`
	URL    string `json:"browser_download_url"`
	Digest string `json:"digest"` // sha256:..., calculado pelo GitHub
	Size   int64  `json:"size"`
}

var (
	reVersion = regexp.MustCompile(`^\d{1,6}(\.\d{1,6}){1,3}$`)
	reDigest  = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// newer diz se a versão a é maior que a b. Uma versão de desenvolvimento nunca
// é comparada, para um teste local não ser trocado pela publicada.
func newer(a, b string) bool {
	if !reVersion.MatchString(a) || !reVersion.MatchString(b) {
		return false
	}
	x, y := strings.Split(a, "."), strings.Split(b, ".")
	for i := range max(len(x), len(y)) {
		var m, n int
		if i < len(x) {
			m, _ = strconv.Atoi(x[i])
		}
		if i < len(y) {
			n, _ = strconv.Atoi(y[i])
		}
		if m != n {
			return m > n
		}
	}
	return false
}

func webClient(limit time.Duration) *http.Client {
	return &http.Client{Timeout: limit, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > 5 || via[0].URL.Scheme == "https" && r.URL.Scheme != "https" {
			return errors.New("redirecionamento recusado")
		}
		return nil
	}}
}

func (u *updates) fetchRelease(arch string) (latest, notes string, asset releaseAsset, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.url, nil)
	if err != nil {
		return
	}
	req.Header.Set("User-Agent", "painel-linux")
	req.Header.Set("Accept", "application/vnd.github+json")
	res, err := u.client.Do(req)
	if err != nil {
		return "", "", asset, errors.New("não consegui falar com o GitHub")
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return "", "", asset, nil // nenhuma versão publicada ainda
	}
	if res.StatusCode != http.StatusOK {
		return "", "", asset, fmt.Errorf("o GitHub respondeu %s", res.Status)
	}
	var v struct {
		Tag    string `json:"tag_name"`
		Body   string `json:"body"`
		Assets []releaseAsset
	}
	if err = json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&v); err != nil {
		return "", "", asset, errors.New("não entendi a resposta do GitHub")
	}
	latest = strings.TrimPrefix(v.Tag, "v")
	if !reVersion.MatchString(latest) {
		return "", "", asset, fmt.Errorf("a versão publicada tem um número inválido: %q", v.Tag)
	}
	for _, a := range v.Assets {
		if a.Name == "painel-linux_"+latest+"_"+arch+".deb" {
			asset = a
		}
	}
	return latest, v.Body, asset, nil
}

func (u *updates) checkPanel() {
	if u.url == "" {
		return
	}
	arch, err := command("dpkg", "--print-architecture")
	var latest, notes string
	var asset releaseAsset
	if err == nil {
		latest, notes, asset, err = u.fetchRelease(arch)
	}
	up := newer(latest, version)
	if err == nil && up && (asset.URL == "" || !reDigest.MatchString(asset.Digest)) {
		err = fmt.Errorf("a versão %s foi publicada sem um pacote conferível para este processador (%s)", latest, arch)
		up = false
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	p := &u.panel
	if err != nil {
		p.Error = err.Error()
		log.Printf("atualização: painel: %v", err)
		return
	}
	*p = panelUpdate{Current: version, Enabled: true, Latest: latest, Notes: notes, Available: up, Checked: time.Now(), asset: asset}
}

// download baixa o pacote e só o entrega se ele for exatamente o publicado.
func (u *updates) download(a releaseAsset, want string) (string, error) {
	res, err := u.client.Get(a.URL)
	if err != nil {
		return "", errors.New("não consegui baixar a versão nova")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("não consegui baixar a versão nova: %s", res.Status)
	}
	if err := os.MkdirAll(u.dir, 0o700); err != nil {
		return "", err
	}
	file := filepath.Join(u.dir, "painel-linux.deb")
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, sum), io.LimitReader(res.Body, maxPackage+1))
	if e := f.Close(); err == nil {
		err = e
	}
	if err == nil && (n > maxPackage || "sha256:"+hex.EncodeToString(sum.Sum(nil)) != a.Digest) {
		err = errors.New("o arquivo baixado não confere com o publicado, por isso não foi instalado")
	}
	if err == nil {
		var name string
		name, err = command("dpkg-deb", "-f", file, "Package", "Version")
		if err == nil && name != "Package: painel-linux\nVersion: "+want {
			err = errors.New("o pacote baixado não é o do painel nesta versão")
		}
	}
	if err != nil {
		os.Remove(file)
		return "", err
	}
	return file, nil
}

// ---- sistema ----

type aptPackage struct {
	Name     string `json:"name"`
	From     string `json:"from"` // vazio quando é um pacote novo, exigido por outro
	To       string `json:"to"`
	Security bool   `json:"security"`
}

var (
	reInst = regexp.MustCompile(`^Inst (\S+)(?: \[([^\]]+)\])? \((\S+) ?([^)]*)\)`)
	reKept = regexp.MustCompile(`(?m)and (\d+) not upgraded\.$`)
)

// parseApt lê a simulação do apt-get.
func parseApt(out string) (pkgs []aptPackage, kept int) {
	pkgs = []aptPackage{}
	for l := range strings.Lines(out) {
		if m := reInst.FindStringSubmatch(l); m != nil {
			src := strings.ToLower(m[4])
			pkgs = append(pkgs, aptPackage{m[1], m[2], m[3], strings.Contains(src, "-security")})
		}
	}
	if m := reKept.FindStringSubmatch(out); m != nil {
		kept, _ = strconv.Atoi(m[1])
	}
	return
}

// apt roda o apt-get com limite de tempo e mensagens em inglês, que o painel lê.
func apt(limit time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	c := exec.CommandContext(ctx, "apt-get", args...)
	c.Env = append(os.Environ(), "LC_ALL=C", "DEBIAN_FRONTEND=noninteractive")
	c.WaitDelay = time.Second
	out, err := c.CombinedOutput()
	return string(out), err
}

func (u *updates) checkSystem() {
	msg := ""
	if out, err := apt(5*time.Minute, "-o", "APT::Update::Error-Mode=any", "update"); err != nil {
		log.Printf("atualização: apt-get update: %v: %s", err, strings.TrimSpace(out))
		msg = "não consegui consultar todos os servidores de pacotes; a lista pode estar incompleta"
	}
	// Só o que atualiza sem remover nada: é o mesmo que o botão faz.
	out, err := apt(time.Minute, "-s", "-o", "Debug::NoLocking=1", "upgrade", "--with-new-pkgs")
	if err != nil {
		log.Printf("atualização: simulação do apt: %v: %s", err, strings.TrimSpace(out))
		msg = "o apt não conseguiu montar a lista de atualizações; no terminal, tente: sudo apt upgrade"
	}
	pkgs, kept := parseApt(out)
	sec := 0
	for _, p := range pkgs {
		if p.Security {
			sec++
		}
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	s := &u.system
	s.Error = msg
	if err != nil {
		return
	}
	s.Packages, s.Kept, s.Security = pkgs, kept, sec
	if msg == "" {
		s.Checked = time.Now()
	}
}

// rebootNeeded diz se uma atualização só vale depois de reiniciar. O Debian nem
// sempre cria o reboot-required, então também compara o kernel em uso com o
// mais novo instalado do mesmo tipo.
func rebootNeeded() bool {
	if _, err := os.Stat("/run/reboot-required"); err == nil {
		return true
	}
	out, err := quick("", "linux-version", "list")
	if err != nil {
		return false
	}
	return newerKernel(readLine("/proc/sys/kernel/osrelease"), strings.Fields(out), func(a, b string) bool {
		_, err := quick("", "linux-version", "compare", a, "gt", b)
		return err == nil
	})
}

func newerKernel(cur string, installed []string, gt func(a, b string) bool) bool {
	flavour := func(v string) string { return v[strings.LastIndex(v, "-")+1:] }
	have, found := false, false
	for _, v := range installed {
		if v == cur {
			have = true
		} else if flavour(v) == flavour(cur) && gt(v, cur) {
			found = true
		}
	}
	return have && found // sem o kernel atual na lista (contêiner, por exemplo) não dá para saber
}

// ---- execução ----

// As atualizações rodam em uma unidade própria do systemd, fora do serviço do
// painel: instalar o painel novo reinicia o serviço, e isso mataria o apt no meio.
// O código de saída vai para um arquivo, que o painel novo lê ao voltar.
const taskScript = `
cd "$1" || exit 1
exec >registro 2>&1 </dev/null
finish() { echo "$1" >codigo.novo; mv codigo.novo codigo; exit "$1"; }
export LC_ALL=C.UTF-8 DEBIAN_FRONTEND=noninteractive NEEDRESTART_SUSPEND=1 HOME=/root
apt() { echo "\$ apt-get $*"; apt-get -q -o Dpkg::Use-Pty=0 -o DPkg::Lock::Timeout=300 -o APT::Sandbox::User=root -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold "$@"; }
# Conclui uma instalação que tenha sido interrompida antes, como por falta de luz.
dpkg --force-confdef --force-confold --configure -a || finish 1
if [ "$2" = sistema ]; then
	apt update || echo "Aviso: nem todos os servidores de pacotes responderam."
	apt -y upgrade --with-new-pkgs || finish 1
	apt clean
	finish 0
fi
cp -p /usr/bin/painel-linux painel-anterior || finish 1
apt -y --reinstall install "$3" || finish 1
# Confere se o painel novo fica de pé; se não ficar, volta ao programa anterior.
sleep 10
if systemctl is-active --quiet painel-linux && [ "$(systemctl show -p NRestarts --value painel-linux)" = 0 ]; then
	rm -f painel-anterior "$3"
	finish 0
fi
echo "O painel novo não iniciou. Voltando para o anterior."
journalctl -u painel-linux -n 20 --no-pager
cp -p painel-anterior /usr/bin/painel-linux.volta && mv /usr/bin/painel-linux.volta /usr/bin/painel-linux
systemctl reset-failed painel-linux
systemctl restart painel-linux
finish 3
`

type taskState struct {
	Kind   string `json:"kind"`  // painel ou sistema
	State  string `json:"state"` // vazio, running, ok, error
	Error  string `json:"error,omitempty"`
	Target string `json:"target,omitempty"`
}

func (u *updates) task() (t taskState) {
	b, err := os.ReadFile(filepath.Join(u.dir, "tarefa"))
	if err != nil {
		return
	}
	t.Kind, t.Target, _ = strings.Cut(strings.TrimSpace(string(b)), " ")
	code := readLine(filepath.Join(u.dir, "codigo"))
	if code == "" {
		out, _ := quick("", "systemctl", "is-active", taskUnit+".service")
		if out == "active" || out == "activating" {
			t.State = "running"
			return
		}
		code = readLine(filepath.Join(u.dir, "codigo")) // pode ter acabado entre as duas leituras
	}
	switch code {
	case "0":
		t.State = "ok"
	case "":
		t.State, t.Error = "error", "a atualização foi interrompida. Tente de novo: ela continua de onde parou"
	case "3":
		t.State, t.Error = "error", "o painel novo não iniciou, e a versão anterior foi mantida"
	default:
		t.State, t.Error = "error", "o apt encontrou um problema; veja os detalhes no registro"
	}
	return
}

func (u *updates) taskLog(*http.Request) (any, error) {
	t := u.task()
	b, _ := os.ReadFile(filepath.Join(u.dir, "registro"))
	if len(b) > maxOutput {
		b = append([]byte("(início cortado)\n"), b[len(b)-maxOutput/2:]...)
	}
	return struct {
		taskState
		Output string `json:"output"`
	}{t, strings.ToValidUTF8(string(b), "")}, nil
}

// ready recusa a atualização quando ela atropelaria, ou seria atropelada por, outra coisa.
func (u *updates) ready() error {
	if _, err := os.Stat("/run/systemd/system"); err != nil {
		return bad("este servidor não usa o systemd; atualize pelo terminal")
	}
	if u.task().State == "running" {
		return &httpError{409, "já há uma atualização em andamento"}
	}
	// O Docker ou o painel podem reiniciar, o que cortaria estas tarefas.
	if busy := u.jobs.running(); len(busy) > 0 {
		return &httpError{409, "espere terminar: " + strings.Join(busy, ", ")}
	}
	if s := u.power.scheduled(); s != nil && s.In < 2*3600 {
		return &httpError{409, "o servidor está marcado para desligar ou reiniciar em menos de duas horas; cancele o horário antes de atualizar"}
	}
	return nil
}

func (u *updates) run(t taskState, args ...string) error {
	if err := os.MkdirAll(u.dir, 0o700); err != nil {
		return err
	}
	for _, f := range []string{"codigo", "registro"} {
		if err := os.Remove(filepath.Join(u.dir, f)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := writeAtomic(filepath.Join(u.dir, "tarefa"), []byte(strings.TrimSpace(t.Kind+" "+t.Target)+"\n"), 0o600); err != nil {
		return err
	}
	a := append([]string{"--quiet", "--collect", "--unit=" + taskUnit, "--description=Atualização pelo Painel Linux", "/bin/sh", "-c", taskScript, "sh", u.dir, t.Kind}, args...)
	if out, err := command("systemd-run", a...); err != nil {
		os.Remove(filepath.Join(u.dir, "tarefa"))
		return fmt.Errorf("não consegui iniciar a atualização: %s", out)
	}
	return nil
}

func (u *updates) begin(fn func() error) (any, error) {
	if !u.starting.TryLock() {
		return nil, &httpError{409, "já há uma atualização em andamento"}
	}
	defer u.starting.Unlock()
	if err := u.ready(); err != nil {
		return nil, err
	}
	return nil, fn()
}

func (u *updates) updateSystem(*http.Request) (any, error) {
	return u.begin(func() error {
		if err := u.run(taskState{Kind: "sistema"}); err != nil {
			return err
		}
		go u.after()
		return nil
	})
}

// after refaz a lista quando a atualização do sistema termina.
func (u *updates) after() {
	for u.task().State == "running" {
		time.Sleep(2 * time.Second)
	}
	u.checking.Lock()
	defer u.checking.Unlock()
	u.checkSystem()
}

func (u *updates) updatePanel(*http.Request) (any, error) {
	return u.begin(func() error {
		u.checkPanel() // o que está publicado agora, e não na última busca
		u.mu.Lock()
		p := u.panel
		u.mu.Unlock()
		if p.Error != "" {
			return &httpError{502, p.Error}
		}
		if !p.Available {
			return bad("o painel já está na versão mais nova")
		}
		file, err := u.download(p.asset, p.Latest)
		if err != nil {
			return &httpError{502, err.Error()}
		}
		return u.run(taskState{Kind: "painel", Target: p.Latest}, file)
	})
}
