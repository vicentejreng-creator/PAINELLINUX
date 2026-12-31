package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/bits"
	"net/http"
	"net/url"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// watcher confere discos e aplicativos de tempos em tempos e conta aos avisos o
// que encontrou. Cada conferência roda separada: um disco travado não pode impedir
// o aviso de que um aplicativo parou.
type watcher struct {
	alerts  *alerts
	storage *storage
	apps    *apps
	docker  *docker
	watch   *appWatch

	dockerFails int  // conferências seguidas sem resposta do Docker
	gone        int  // discos ausentes na última conferência
	dockerSeen  bool // o Docker já respondeu desde que o painel ligou

	spaceMu, healthMu, appsMu sync.Mutex

	mu       sync.Mutex
	noHealth map[string]string // discos que não informam a saúde: chave e nome
}

func newWatcher(a *alerts, st *storage, ap *apps, d *docker) *watcher {
	w := &watcher{alerts: a, storage: st, apps: ap, docker: d, watch: newAppWatch(), noHealth: map[string]string{}}
	a.noHealth = w.withoutHealth
	a.recheck = func() { w.checkSpace(); w.checkHealth() }
	return w
}

func (w *watcher) run() {
	every := func(wait, d time.Duration, fn func()) {
		time.Sleep(wait)
		for {
			fn()
			time.Sleep(d)
		}
	}
	go w.events()
	go every(5*time.Second, 30*time.Second, w.checkApps)
	go every(time.Minute, 5*time.Minute, w.checkSpace)
	go every(2*time.Minute, time.Hour, w.checkHealth)
	go every(2*time.Minute, 30*time.Second, w.checkGone)
}

// bytesText escreve tamanhos como a tela: base 1000 e vírgula.
func bytesText(b uint64) string {
	v, i := float64(b), 0
	for v >= 1000 && i < 5 {
		v, i = v/1000, i+1
	}
	prec := 0
	if v < 10 && i > 0 {
		prec = 1
	}
	s := strings.TrimSuffix(strconv.FormatFloat(v, 'f', prec, 64), ".0")
	return strings.Replace(s, ".", ",", 1) + " " + []string{"B", "kB", "MB", "GB", "TB", "PB"}[i]
}

func diskTitle(d *blk) string {
	if m := str(d.Model); m != "" {
		return m
	}
	return "Disco " + d.Name
}

// ---- espaço ----

type space struct {
	key, name  string
	used, free uint64
}

func (w *watcher) spaces() []space {
	disks, err := w.storage.scan()
	if err != nil {
		return nil
	}
	var out []space
	seen := map[string]bool{}
	for _, d := range disks {
		d.walk(func(n *blk) {
			ms := n.mounts()
			if slices.Contains(ms, "/") { // no Btrfs, a mesma partição aparece também como /home
				ms = []string{"/"}
			}
			for _, m := range ms {
				key := str(n.UUID)
				if key == "" {
					key = m
				}
				// A partição do EFI só tem o que o sistema põe nela.
				if m == "[SWAP]" || under(m, "/boot/efi") || seen[key] {
					continue
				}
				seen[key] = true
				_, used, free := usage(m)
				// Um pen drive de instalação está sempre cheio, e não há o que fazer.
				if used+free == 0 || readOnly(m) {
					return
				}
				name := "O disco do sistema"
				if m != "/" {
					name = "O disco em " + m
					if external(d) {
						name = "O disco externo em " + m
					}
				}
				out = append(out, space{"space:" + key, name, used, free})
				return
			}
		})
	}
	if !slices.ContainsFunc(out, func(s space) bool { return s.name == "O disco do sistema" }) {
		if _, used, free := usage("/"); used+free > 0 { // raiz em ZFS ou rede
			out = append(out, space{"space:/", "O disco do sistema", used, free})
		}
	}
	return out
}

func readOnly(path string) bool {
	var st syscall.Statfs_t
	return syscall.Statfs(path, &st) == nil && st.Flags&1 != 0 // ST_RDONLY
}

const almostFull = 98

func judgeSpace(all []space, limit int, active func(string) bool) (f findings) {
	for _, s := range all {
		pct := percent(s.used, s.used+s.free)
		p := problem{Key: s.key, Level: 1, Title: "Disco enchendo",
			Text: fmt.Sprintf("%s está %d%% ocupado. Restam %s de %s.", s.name, int(pct), bytesText(s.free), bytesText(s.used+s.free)),
			Done: s.name + " voltou a ter espaço livre."}
		switch {
		case pct >= almostFull:
			p.Level, p.Title = 2, "Disco quase sem espaço"
			p.Text += " Apague ou mova arquivos logo: sem espaço, os aplicativos podem parar."
			f.bad = append(f.bad, p)
		case pct >= float64(limit):
			f.bad = append(f.bad, p)
		case pct < float64(limit)-2 || !active(s.key): // folga para não ficar avisando no vai e vem
			f.ok = append(f.ok, s.key)
		}
	}
	return
}

func (w *watcher) checkSpace() {
	w.spaceMu.Lock()
	defer w.spaceMu.Unlock()
	w.alerts.report(alertSpace, judgeSpace(w.spaces(), w.alerts.limit(), w.alerts.isActive))
}

// ---- saúde ----

func judgeHealth(key, name string, v smartView) (f findings) {
	p := problem{Key: key, Title: "Disco com sinais de defeito"}
	switch n := v.Realloc + v.Pending; {
	case !v.Passed:
		p.Level, p.Title = 1000, "Disco falhando"
		p.Text = name + " informa que está falhando. Copie os seus arquivos para outro lugar agora."
	case n > 0:
		// Avisa de novo só quando a quantidade dobra.
		p.Level = 1 + bits.Len64(uint64(n))
		p.Text = fmt.Sprintf("%s tem %d setores com defeito. Ele ainda funciona, mas copie os arquivos importantes para outro lugar enquanto dá tempo.", name, n)
		if n == 1 {
			p.Text = strings.Replace(p.Text, "1 setores", "1 setor", 1)
		}
	case v.WearUsed >= 90:
		p.Level, p.Title = 1, "SSD perto do fim da vida útil"
		p.Text = fmt.Sprintf("%s já consumiu %d%% da vida útil prevista. Planeje a troca e mantenha um backup.", name, v.WearUsed)
	default:
		f.ok = []string{key}
		return
	}
	f.bad = []problem{p}
	return
}

func (w *watcher) checkHealth() {
	w.healthMu.Lock()
	defer w.healthMu.Unlock()
	disks, err := w.storage.scan()
	if err != nil {
		return
	}
	present := map[string]bool{}
	for _, d := range disks {
		name := diskName(d)
		present[d.Name] = true
		v, asleep := readSmart(d, true)
		if asleep {
			continue // não acorda o disco só para isso; confere na próxima vez
		}
		w.mu.Lock()
		if v.Supported {
			delete(w.noHealth, d.Name)
		} else {
			w.noHealth[d.Name] = name
		}
		w.mu.Unlock()
		if v.Supported {
			// O número que o lsblk mostra pode ser o da baia, igual para todos os
			// HDs dela: um HD bom daria por resolvido o defeito do vizinho.
			key, old := healthKey(d, v)
			f := judgeHealth(key, name, v)
			if old != key {
				f.forget = append(f.forget, old)
			}
			w.alerts.report(alertHealth, f)
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for k := range w.noHealth {
		if !present[k] {
			delete(w.noHealth, k)
		}
	}
}

func (w *watcher) withoutHealth() (out []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, n := range w.noHealth {
		out = append(out, n)
	}
	slices.Sort(out)
	return
}

func healthKey(d *blk, v smartView) (key, old string) {
	old = "health:" + str(d.Serial)
	if str(d.Serial) == "" {
		old = "health:" + d.Name
	}
	if v.Serial == "" {
		return old, old
	}
	return "health:" + v.Serial, old
}

// diskName distingue os HDs iguais de uma baia pela pasta em que estão.
func diskName(d *blk) string {
	name := diskTitle(d) + " (" + bytesText(d.Size)
	var dirs []string
	d.walk(func(n *blk) {
		for _, m := range n.mounts() {
			if userMount(m) {
				dirs = append(dirs, m)
			}
		}
	})
	if len(dirs) > 0 {
		name += ", em " + strings.Join(dirs, " e ")
	}
	return name + ")"
}

// ---- discos que sumiram ----

const goneKey = "gone"

// judgeGone faz um aviso só: quando uma baia desliga, somem todos de uma vez.
func judgeGone(gone []absentDisk, apps []string) (f findings) {
	if len(gone) == 0 {
		return findings{ok: []string{goneKey}}
	}
	var dirs []string
	for _, g := range gone {
		dirs = append(dirs, g.Dir)
	}
	p := problem{Key: goneKey, Level: len(gone), Title: "Disco desconectado", Done: "Os discos que faltavam voltaram."}
	if len(gone) == 1 {
		p.Text = "O disco de " + dirs[0] + " não está conectado ou não abre, e ninguém o ejetou pelo painel."
		p.Done = "O disco que faltava voltou."
	} else {
		p.Title = fmt.Sprintf("%d discos desconectados", len(gone))
		p.Text = "Os discos de " + strings.Join(dirs, ", ") + " não estão conectados ou não abrem, e ninguém os ejetou pelo painel."
	}
	p.Text += " Confira o cabo USB e a energia."
	if len(apps) > 0 {
		p.Text += " Aplicativos que usam: " + strings.Join(apps, ", ") + "."
	}
	f.bad = []problem{p}
	return
}

// checkGone espera duas conferências seguidas: uma baia pode reiniciar sozinha.
func (w *watcher) checkGone() {
	all, err := w.storage.absent()
	if err != nil {
		return
	}
	gone := slices.DeleteFunc(all, func(a absentDisk) bool { return a.Released })
	if n := len(gone); n > 0 && n != w.gone {
		w.gone = n
		return
	}
	w.gone = len(gone)
	mute, err := w.storage.mute()
	if err != nil {
		return
	}
	w.alerts.report(alertHealth, judgeMute(mute, gone))
	if len(mute) > 0 {
		return // o que falta já foi dito no aviso de cima
	}
	var apps []string
	for _, g := range gone {
		for _, a := range w.storage.usedBy(g.Dir) {
			if !slices.Contains(apps, a) {
				apps = append(apps, a)
			}
		}
	}
	w.alerts.report(alertHealth, judgeGone(gone, apps))
}

// smartctl devolve o JSON; o código de saída é um mapa de bits de avisos.
func smartctl(dev string, args ...string) (out []byte, asleep bool) {
	// Alguns adaptadores USB travam com esses comandos.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out, _ = exec.CommandContext(ctx, "smartctl", append(append([]string{"-j", "-i", "-H", "-A"}, args...), dev)...).Output()
	return out, smartAsleep(out)
}

// smartAsleep reconhece a resposta do "-n standby" para um disco em repouso.
func smartAsleep(b []byte) bool {
	var v struct {
		Smartctl struct {
			Messages []struct{ String string }
		}
		Power *struct {
			Value *int `json:"ata_value"`
		} `json:"power_mode"`
		Status *struct{} `json:"smart_status"`
	}
	if json.Unmarshal(b, &v) != nil || v.Status != nil {
		return false
	}
	for _, m := range v.Smartctl.Messages {
		if s := strings.ToUpper(m.String); strings.Contains(s, "STANDBY") || strings.Contains(s, "SLEEP") {
			return true
		}
	}
	return v.Power != nil && v.Power.Value != nil && *v.Power.Value == 0
}

// readSmart lê a saúde do disco. Com gentle, um disco em repouso não é acordado.
func readSmart(d *blk, gentle bool) (v smartView, asleep bool) {
	var args []string
	if gentle {
		args = []string{"-n", "standby"}
	}
	out, asleep := smartctl(d.Path, args...)
	if asleep {
		return smartView{}, true
	}
	v = parseSmart(out)
	if !v.Supported && str(d.Tran) == "usb" {
		out, asleep = smartctl(d.Path, append(args, "-d", "sat")...)
		if w := parseSmart(out); w.Supported || asleep {
			v = w
		}
		if !v.Supported && !asleep { // alguns circuitos só aceitam o comando curto
			out, asleep = smartctl(d.Path, append(args, "-d", "sat,12")...)
			if w := parseSmart(out); w.Supported || asleep {
				v = w
			}
		}
	}
	return v, asleep
}

// ---- aplicativos ----

type dockerEvent struct {
	Action string
	Actor  struct {
		ID         string
		Attributes map[string]string
	}
	TimeNano int64 `json:"timeNano"`
}

// appWatch separa um aplicativo que parou sozinho de um que alguém parou. O Docker
// só conta a diferença nos eventos: quem para um container gera antes um "kill".
type appWatch struct {
	mu      sync.Mutex
	running map[string]bool // já foi visto ligado
	down    map[string]int  // conferências seguidas em que apareceu parado
	killed  map[string]time.Time
	wanted  map[string]bool        // parado por alguém
	deaths  map[string][]time.Time // paradas por conta própria
}

func newAppWatch() *appWatch {
	return &appWatch{running: map[string]bool{}, down: map[string]int{}, killed: map[string]time.Time{}, wanted: map[string]bool{}, deaths: map[string][]time.Time{}}
}

const (
	loopWindow = 10 * time.Minute
	loopDeaths = 3
)

func (w *appWatch) event(e dockerEvent) {
	w.mu.Lock()
	defer w.mu.Unlock()
	id, at := e.Actor.ID, time.Unix(0, e.TimeNano)
	switch e.Action {
	case "kill":
		// Outros sinais, como HUP, só pedem para o programa reler a configuração.
		if s := e.Actor.Attributes["signal"]; s == "9" || s == "15" || s == "2" || s == "3" {
			w.killed[id] = at
		}
	case "die":
		if k, ok := w.killed[id]; ok && at.Sub(k) < 30*time.Second {
			w.wanted[id] = true
		} else {
			w.deaths[id] = append(w.deaths[id], at)
		}
	case "stop":
		w.wanted[id] = true
		// O "stop" chega depois do "die": com um tempo de espera longo, ou outro
		// sinal de parada, a morte tinha sido contada como falha.
		if ds := w.deaths[id]; len(ds) > 0 && at.Sub(ds[len(ds)-1]) < 5*time.Second {
			w.deaths[id] = ds[:len(ds)-1]
		}
	case "start":
		delete(w.wanted, id)
		delete(w.killed, id)
	case "destroy":
		w.drop(id)
	}
}

func (w *appWatch) drop(id string) {
	delete(w.running, id)
	delete(w.down, id)
	delete(w.killed, id)
	delete(w.wanted, id)
	delete(w.deaths, id)
}

// dockerDown esquece as paradas pedidas há pouco: foi o próprio Docker que
// desligou os containers ao parar, e não alguém.
func (w *appWatch) dockerDown(now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for id, at := range w.killed {
		if now.Sub(at) < time.Minute {
			delete(w.wanted, id)
		}
	}
}

type exitInfo struct {
	Code    int
	OOM     bool
	Restart string // política de reinício
}

// check compara os containers com o que já se sabia. title dá o nome do aplicativo
// e busy diz se o painel está mexendo nele agora.
func (w *appWatch) check(now time.Time, cs []container, known []string, inspect func(id string) (exitInfo, error), title func(container) string, busy func(project string) bool) (f findings) {
	w.mu.Lock()
	defer w.mu.Unlock()
	present := map[string]bool{}
	for _, c := range cs {
		key := "app:" + c.ID
		present[c.ID] = true
		project := c.Labels["com.docker.compose.project"]
		if project != "" && busy(project) {
			delete(w.down, c.ID)
			continue
		}
		ds := slices.DeleteFunc(w.deaths[c.ID], func(t time.Time) bool { return now.Sub(t) > loopWindow })
		w.deaths[c.ID] = ds
		if c.State == "running" {
			w.running[c.ID] = true
		}
		loop := len(ds) >= loopDeaths
		stopped := c.State == "exited" || c.State == "dead"
		switch {
		case w.wanted[c.ID] && c.State != "running":
			delete(w.down, c.ID)
			f.forget = append(f.forget, key)
			continue
		case !loop && c.State == "running":
			delete(w.down, c.ID)
			if len(ds) == 0 {
				f.ok = append(f.ok, key)
			}
			continue
		case !loop && !stopped, stopped && !w.running[c.ID]:
			continue // criado, pausado, reiniciando pela primeira vez, ou já estava parado
		}
		if w.down[c.ID]++; !loop && w.down[c.ID] < 2 {
			continue // pode estar só sendo recriado
		}
		info, err := inspect(c.ID)
		if err != nil {
			continue
		}
		auto := info.Restart != "" && info.Restart != "no"
		if !loop && (info.Code == 0 || project == "" && !auto) {
			continue // terminou o trabalho dele, ou foi um comando avulso no terminal
		}
		name := title(c)
		p := problem{Key: key, Level: 1, Title: "Aplicativo parado", Done: name + " voltou a funcionar.",
			Text: fmt.Sprintf("%s parou de funcionar sozinho.", name)}
		if loop {
			p.Title, p.Text = "Aplicativo com problema", fmt.Sprintf("%s está parando e reiniciando sem conseguir ficar ligado.", name)
		}
		if info.OOM {
			p.Text += " Faltou memória no servidor."
		}
		p.Text += " No painel, abra as opções do aplicativo e toque em Ver logs para saber o motivo."
		f.bad = append(f.bad, p)
	}
	for id := range w.running {
		if !present[id] {
			w.drop(id)
		}
	}
	for _, k := range known { // removido ou recriado, talvez com o painel desligado
		if id, ok := strings.CutPrefix(k, "app:"); ok && !present[id] {
			f.forget = append(f.forget, k)
		}
	}
	return
}

func (a *alerts) activeKeys() (out []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for k := range a.st.Active {
		out = append(out, k)
	}
	return
}

func (w *watcher) title(c container) string {
	p := c.Labels["com.docker.compose.project"]
	if p == "" || !reApp.MatchString(p) || !w.apps.exists(p) {
		return "O aplicativo " + c.name()
	}
	t := w.apps.meta(p).Title
	// Um aplicativo com vários containers, como o Immich, diz qual deles parou.
	if s := c.Labels["com.docker.compose.service"]; s != "" && s != p {
		return fmt.Sprintf("O aplicativo %s (parte %s)", t, s)
	}
	return "O aplicativo " + t
}

func (w *watcher) inspect(id string) (exitInfo, error) {
	var v struct {
		State struct {
			ExitCode  int
			OOMKilled bool
		}
		HostConfig struct{ RestartPolicy struct{ Name string } }
	}
	err := w.docker.call("GET", "/containers/"+id+"/json", nil, &v)
	return exitInfo{v.State.ExitCode, v.State.OOMKilled, v.HostConfig.RestartPolicy.Name}, err
}

func (w *watcher) checkApps() {
	w.appsMu.Lock()
	defer w.appsMu.Unlock()
	cs, err := w.docker.ps(true)
	if err != nil {
		w.dockerFailed()
		return
	}
	w.dockerFails, w.dockerSeen = 0, true
	f := w.watch.check(time.Now(), cs, w.alerts.activeKeys(), w.inspect, w.title, w.apps.working)
	f.ok = append(f.ok, "docker")
	w.alerts.report(alertApps, f)
}

// dockerFailed avisa quando o Docker inteiro para. A espera cobre uma atualização
// dele e, se ele ainda não respondeu desde que o servidor ligou, a inicialização.
func (w *watcher) dockerFailed() {
	w.dockerFails++
	limit := 6
	if !w.dockerSeen {
		limit = 20
	}
	if w.dockerFails < limit || !w.apps.any() {
		return
	}
	w.alerts.report(alertApps, findings{bad: []problem{{Key: "docker", Level: 1, Title: "O Docker parou",
		Text: "O Docker não está respondendo, e os aplicativos dependem dele. Se reiniciar o servidor não resolver, veja o motivo no terminal com: sudo journalctl -u docker",
		Done: "O Docker voltou a funcionar."}}})
}

// events acompanha o Docker. Se a conexão cair, retoma de onde parou.
func (w *watcher) events() {
	hc := &http.Client{Transport: w.docker.hc.Transport} // sem limite de tempo: a resposta não termina
	since := time.Now()
	for {
		q := url.Values{"since": {fmt.Sprintf("%d.%09d", since.Unix(), since.Nanosecond())},
			"filters": {`{"type":["container"],"event":["kill","die","stop","start","destroy"]}`}}
		if res, err := hc.Get("http://docker/events?" + q.Encode()); err == nil {
			if res.StatusCode == 200 {
				dec := json.NewDecoder(res.Body)
				for {
					var e dockerEvent
					if dec.Decode(&e) != nil {
						break
					}
					w.watch.event(e)
					since = time.Unix(0, e.TimeNano+1)
				}
				w.watch.dockerDown(time.Now())
			}
			res.Body.Close()
		}
		time.Sleep(5 * time.Second)
	}
}
