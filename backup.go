package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	bkFolders = "pastas"
	bkApps    = "aplicativos"
	bkInstall = "instalacao"
)

// backup copia as pastas escolhidas e os aplicativos para outro disco, no
// horário marcado, e os traz de volta. O disco nunca é formatado por aqui.
type backup struct {
	dir     string // onde ficam backup.json e backup-estado.json
	apps    *apps
	docker  *docker
	storage *storage
	network *network
	jobs    *jobs
	// notify avisa a pessoa quando um backup automático falha. Pode ser nil.
	notify func(kind, title, text string)
	// updating diz se uma atualização está em andamento: ela pode reiniciar o
	// Docker ou o painel no meio da cópia. Pode ser nil.
	updating func() bool

	mu     sync.Mutex
	conf   bkConfig
	state  bkState
	cancel context.CancelFunc
	busy   string // "", "backup" ou "restore"
	job    string
	phase  string
	prog   bkProgress
	disks  map[string]*heldDisk
}

type bkConfig struct {
	Enabled bool     `json:"enabled"`
	Disk    string   `json:"disk"` // UUID
	Name    string   `json:"name"` // nome do disco, para as mensagens
	Folders []string `json:"folders"`
	AllApps bool     `json:"allApps"`
	Apps    []string `json:"apps"`
	Days    []int    `json:"days"` // 0 é domingo
	Time    string   `json:"time"`
	Keep    int      `json:"keep"`
}

type bkResult struct {
	Kind     string    `json:"kind"`   // backup ou restore
	Status   string    `json:"status"` // ok, warn, error ou canceled
	Auto     bool      `json:"auto"`
	Started  time.Time `json:"started"`
	Finished time.Time `json:"finished"`
	Message  string    `json:"message"`
	Warnings []string  `json:"warnings,omitempty"`
}

// bkState sobrevive a um reinício do painel no meio de uma tarefa.
type bkState struct {
	Slot    time.Time           `json:"slot"` // último horário marcado já atendido
	Running *bkResult           `json:"running,omitempty"`
	Stopped map[string][]string `json:"stopped,omitempty"` // aplicativos parados por nós
	Swaps   []bkSwap            `json:"swaps,omitempty"`
	Stages  []string            `json:"stages,omitempty"`
	History []bkResult          `json:"history"` // do mais novo para o mais antigo
}

func newBackup(dir string, a *apps, d *docker, st *storage, js *jobs) *backup {
	b := &backup{dir: dir, apps: a, docker: d, storage: st, jobs: js, disks: map[string]*heldDisk{}}
	b.conf = bkConfig{AllApps: true, Days: []int{0, 1, 2, 3, 4, 5, 6}, Time: "03:00", Keep: 7, Folders: []string{}, Apps: []string{}}
	if err := errors.Join(decodeJSONFile(b.confFile(), &b.conf), decodeJSONFile(b.stateFile(), &b.state)); err != nil {
		log.Printf("backup: não consegui ler a configuração: %v", err)
	}
	return b
}

func (b *backup) confFile() string  { return filepath.Join(b.dir, "backup.json") }
func (b *backup) stateFile() string { return filepath.Join(b.dir, "backup-estado.json") }

func (b *backup) setState(fn func(*bkState)) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	fn(&b.state)
	j, err := json.MarshalIndent(b.state, "", " ")
	if err != nil {
		return err
	}
	return writeAtomic(b.stateFile(), j, 0o600)
}

func human(n int64) string {
	f, i, u := float64(n), 0, []string{"B", "kB", "MB", "GB", "TB"}
	for f >= 1000 && i < len(u)-1 {
		f, i = f/1000, i+1
	}
	d := 0
	if i > 0 && f < 10 {
		d = 1
	}
	return strings.Replace(strconv.FormatFloat(f, 'f', d, 64), ".", ",", 1) + " " + u[i]
}

// ---- horário ----

func parseClock(s string) (h, m int, err error) {
	t, err := time.Parse("15:04", s)
	if err != nil {
		return 0, 0, bad("horário inválido")
	}
	return t.Hour(), t.Minute(), nil
}

// slots devolve o último horário marcado até now e o próximo depois dele.
func (c bkConfig) slots(now time.Time) (last, next time.Time) {
	h, m, err := parseClock(c.Time)
	if err != nil {
		return
	}
	for d := -7; d <= 7; d++ {
		t := time.Date(now.Year(), now.Month(), now.Day()+d, h, m, 0, 0, now.Location())
		if !slices.Contains(c.Days, int(t.Weekday())) {
			continue
		}
		if !t.After(now) {
			last = t
		} else if next.IsZero() {
			next = t
		}
	}
	return
}

// due diz se há um horário marcado ainda não atendido. Vale também para o que
// passou com o servidor desligado.
func (b *backup) due(now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.conf.Enabled || b.busy != "" {
		return false
	}
	last, _ := b.conf.slots(now)
	return !last.IsZero() && last.After(b.state.Slot)
}

func (b *backup) loop() {
	b.resume()
	// Dá tempo de os discos e o Docker subirem quando o servidor acabou de ligar.
	time.Sleep(2 * time.Minute)
	for ; ; time.Sleep(20 * time.Second) {
		if now := time.Now(); b.due(now) && !b.blocked() {
			if _, err := b.start(true); err != nil {
				log.Printf("backup automático: %v", err)
			}
		}
	}
}

// resume arruma o que ficou pela metade se o painel ou o servidor reiniciou no
// meio de uma tarefa: devolve dados trocados e liga os aplicativos parados.
func (b *backup) resume() {
	b.mu.Lock()
	st := b.state
	b.mu.Unlock()
	if st.Running == nil && len(st.Swaps)+len(st.Stages)+len(st.Stopped) == 0 {
		return
	}
	if _, err := b.begin("backup"); err != nil {
		return
	}
	failed := false
	for _, w := range slices.Backward(st.Swaps) {
		if err := w.undo(); err != nil {
			failed = true
			log.Printf("backup: não consegui devolver %s: %v", w.Path, err)
		}
	}
	if !failed {
		for _, d := range st.Stages {
			if strings.HasPrefix(filepath.Base(d), ".painel-restaurar-") {
				_ = os.RemoveAll(d)
			}
		}
	}
	_ = b.setState(func(s *bkState) {
		if !failed {
			s.Swaps, s.Stages = nil, nil
		}
	})
	if r := st.Running; r != nil {
		r.Status, r.Finished = "error", time.Now()
		r.Message = "Foi interrompido porque o painel ou o servidor reiniciou."
		b.record(*r)
	}
	b.end()
	if len(st.Stopped) == 0 {
		return
	}
	j := &job{}
	for try := 0; try < 30; try++ {
		if err := b.startApps(j); err == nil {
			return
		}
		time.Sleep(10 * time.Second)
	}
	log.Printf("backup: não consegui religar os aplicativos: %s", j.out)
}

// record guarda o resultado no histórico e avisa se um automático falhou.
func (b *backup) record(r bkResult) {
	if err := b.setState(func(s *bkState) {
		s.Running = nil
		s.History = append([]bkResult{r}, s.History...)
		if len(s.History) > 20 {
			s.History = s.History[:20]
		}
	}); err != nil {
		log.Printf("backup: não consegui gravar o histórico: %v", err)
	}
	if !r.Auto || b.notify == nil {
		return
	}
	switch r.Status {
	case "error":
		b.notify("backup", "O backup automático falhou", r.Message)
	case "warn":
		text := r.Message
		if len(r.Warnings) > 0 {
			text += "\n" + strings.Join(r.Warnings[:min(3, len(r.Warnings))], "\n")
		}
		b.notify("backup", "O backup automático terminou com avisos", text)
	}
}

// ---- disco de backup ----

type bkDisk struct {
	UUID    string `json:"uuid"`
	Title   string `json:"title"`
	Fstype  string `json:"fstype"`
	Mount   string `json:"mount"`
	Size    uint64 `json:"size"`
	Free    uint64 `json:"free"`
	Extern  bool   `json:"external"`
	Network bool   `json:"network,omitempty"`
	Warning string `json:"warning,omitempty"`
}

// candidates são os volumes que podem guardar o backup: já formatados e fora
// dos discos do sistema.
func (s *storage) candidates() ([]bkDisk, error) {
	v, err := s.list(nil)
	if err != nil {
		return nil, err
	}
	out := []bkDisk{}
	for _, d := range v.([]diskView) {
		if d.System || d.RO {
			continue
		}
		for _, p := range d.Parts {
			if p.UUID == "" || !mountable(p.Fstype) || !p.Can && !p.Unmount || p.Fstype == "vfat" && p.Size < 1e9 {
				continue
			}
			k := bkDisk{UUID: p.UUID, Fstype: p.Fstype, Size: p.Size, Free: p.Free, Extern: d.External}
			k.Title = p.Label
			if k.Title == "" {
				k.Title = d.Model
			}
			if k.Title == "" {
				k.Title = p.Name
			}
			if len(p.Mounts) > 0 {
				k.Mount = p.Mounts[0]
			}
			switch p.Fstype {
			case "vfat":
				k.Warning = "Este disco está em FAT32: arquivos de 4 GB ou mais não serão copiados."
			case "ext2", "ext3", "ext4", "xfs", "btrfs", "f2fs":
			default:
				k.Warning = "Neste formato, quem tem conta neste servidor ou ligar o disco em outro computador consegue abrir as cópias."
			}
			out = append(out, k)
		}
	}
	return out, nil
}

func (b *backup) candidates() ([]bkDisk, error) {
	l, err := b.storage.candidates()
	if err == nil && b.network != nil {
		l = append(l, b.network.candidates()...)
	}
	return l, err
}

// scan lista os discos e as unidades de rede, para saber o que fica junto com o quê.
func (b *backup) scan() ([]*blk, error) {
	l, err := b.storage.scan()
	if err == nil && b.network != nil {
		l = append(l, b.network.asDisks()...)
	}
	return l, err
}

// heldDisk é um disco aberto pelo backup. Enquanto está aberto ele não pode ser
// desmontado: sem isso, a cópia continuaria na pasta vazia do disco do sistema.
type heldDisk struct {
	root    *os.Root
	dir     string
	node    string // nome do volume, para desmontar no fim
	refs    int
	mounted bool // fomos nós que montamos
}

func (b *backup) hold(uuid string) (*heldDisk, error) {
	s := b.storage
	var unit netConf
	id, remote := strings.CutPrefix(uuid, netKey)
	if remote {
		var err error
		if b.network == nil {
			return nil, bad("unidade de rede inválida")
		}
		if unit, err = b.network.ready(id); err != nil { // antes da trava: pode demorar
			return nil, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if h := b.disks[uuid]; h != nil {
		h.refs++
		return h, nil
	}
	if remote {
		h := &heldDisk{dir: unit.dir(), refs: 1}
		if err := h.open(); err != nil {
			return nil, err
		}
		b.disks[uuid] = h
		return h, nil
	}
	disks, err := s.scan()
	if err != nil {
		return nil, err
	}
	var n *blk
	for _, d := range disks {
		d.walk(func(x *blk) {
			if uuid != "" && str(x.UUID) == uuid && (n == nil || len(n.mounts()) == 0) {
				n = x
			}
		})
	}
	if n == nil {
		return nil, &httpError{409, "o disco de backup não está conectado"}
	}
	h := &heldDisk{node: n.Name, refs: 1}
	if ms := n.mounts(); len(ms) > 0 {
		if h.dir = ms[0]; !userMount(h.dir) {
			return nil, bad("o disco de backup está em uso pelo sistema")
		}
	} else {
		if !mountable(str(n.Fstype)) {
			return nil, bad("não sei usar o formato do disco de backup")
		}
		h.dir = "/mnt/painel-backup-" + n.Name
		if err := s.mountAt(n, h.dir, false); err != nil {
			return nil, err
		}
		h.mounted = true
	}
	if err := h.open(); err != nil {
		if h.mounted {
			_, _ = command("umount", h.dir)
		}
		return nil, err
	}
	b.disks[uuid] = h
	return h, nil
}

// open abre a pasta do disco e confere que ele está mesmo montado ali.
func (h *heldDisk) open() (err error) {
	if h.root, err = os.OpenRoot(h.dir); err != nil {
		return err
	}
	var in, up syscall.Stat_t
	err = errors.Join(syscall.Stat(h.dir, &in), syscall.Stat(filepath.Dir(h.dir), &up))
	if err == nil && in.Dev == up.Dev {
		err = &httpError{409, "o disco de backup não está montado"}
	}
	if err != nil {
		h.root.Close()
	}
	return err
}

func (b *backup) drop(h *heldDisk) {
	b.storage.mu.Lock()
	defer b.storage.mu.Unlock()
	if h.refs--; h.refs > 0 {
		return
	}
	for k, x := range b.disks {
		if x == h {
			delete(b.disks, k)
		}
	}
	h.root.Close()
	if h.mounted {
		if _, err := command("umount", h.dir); err != nil {
			log.Printf("backup: não consegui desmontar %s: %v", h.dir, err)
			return
		}
		_ = os.Remove(h.dir)
	}
}

// uses é chamada com storage.mu travado, ao desmontar um disco.
func (b *backup) uses(dir string) bool {
	for _, h := range b.disks {
		if h.dir == dir {
			return true
		}
	}
	return false
}

// sameDisk diz se um caminho está no mesmo disco físico que o backup.
func sameDisk(disks []*blk, p, uuid string) bool {
	var dest, src *blk
	best := ""
	for _, d := range disks {
		d.walk(func(n *blk) {
			if uuid != "" && str(n.UUID) == uuid {
				dest = d
			}
			for _, m := range n.mounts() {
				if strings.HasPrefix(m, "/") && under(p, m) && len(m) > len(best) {
					best, src = m, d
				}
			}
		})
	}
	return dest != nil && src == dest
}

// ---- o que entra no backup ----

func systemBind(p string) bool {
	if p == "/" || p == "/var/lib/docker" {
		return true
	}
	for _, d := range []string{"/proc", "/sys", "/dev", "/run", "/var/run", "/etc", "/lib", "/lib64", "/usr", "/bin", "/sbin", "/boot"} {
		if under(p, d) && !strings.HasPrefix(p, "/run/media/") {
			return true
		}
	}
	return false
}

type bkSkip struct {
	Path string `json:"path"`
	Why  string `json:"why"`
}

// project lista os containers de um aplicativo do painel.
func (a *apps) project(name string) ([]container, error) {
	cs, err := a.docker.ps(true)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(cs, func(c container) bool { return c.Labels["com.docker.compose.project"] != name }), nil
}

// running devolve os serviços ligados de um aplicativo.
func (a *apps) running(name string) ([]string, error) {
	cs, err := a.project(name)
	out := []string{}
	for _, c := range cs {
		if s := c.Labels["com.docker.compose.service"]; (c.State == "running" || c.State == "restarting") && s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return out, err
}

// appRoots lista as pastas e volumes com os dados de um aplicativo. As pastas de
// mídia (filmes, fotos) ficam de fora: são grandes e podem ser escolhidas à parte.
func (b *backup) appRoots(name, disk string, disks []*blk) (roots []bkRoot, skip []bkSkip, err error) {
	base := path.Join(bkApps, name)
	cs, err := b.apps.project(name)
	if err != nil {
		return nil, nil, err
	}
	add := func(r bkRoot) {
		if r.Store != path.Join(base, bkInstall) && sameDisk(disks, r.Path, disk) {
			skip = append(skip, bkSkip{r.Path, "já fica no disco ou computador que guarda o backup"})
			return
		}
		r.App = name
		roots = append(roots, r)
	}
	home, err := filepath.EvalSymlinks(b.apps.path(name))
	if err != nil {
		return nil, nil, err
	}
	add(bkRoot{Path: home, Store: path.Join(base, bkInstall)})
	data := b.apps.meta(name).Data
	if p, err := filepath.EvalSymlinks(data); err == nil && data != "" {
		data = p
	}
	var binds []string
	if data != "" && !systemBind(data) && exists(data) {
		binds = append(binds, data)
	}
	seen := map[string]bool{}
	for _, c := range cs {
		for _, m := range c.Mounts {
			switch m.Type {
			case "volume":
				if seen[m.Name] {
					continue
				}
				seen[m.Name] = true
				v, err := b.docker.volume(m.Name)
				if err != nil {
					return nil, nil, err
				}
				if v.Driver != "local" || len(v.Options) > 0 {
					skip = append(skip, bkSkip{"volume " + m.Name, "não fica neste servidor"})
					continue
				}
				p, err := filepath.EvalSymlinks(v.Mountpoint)
				if err != nil {
					return nil, nil, err
				}
				add(bkRoot{Path: p, Store: path.Join(base, "volumes", safeName(m.Name)), Volume: m.Name, Labels: v.Labels})
			case "bind":
				p, err := filepath.EvalSymlinks(m.Source)
				if err != nil || systemBind(p) || seen[p] {
					continue
				}
				seen[p] = true
				if data != "" && !under(p, data) && !under(p, home) || data == "" && userMount(p) {
					skip = append(skip, bkSkip{p, "pasta de arquivos; se quiser, acrescente em Pastas"})
				} else {
					binds = append(binds, p)
				}
			}
		}
	}
	slices.Sort(binds) // as de fora vêm antes das de dentro
	kept := []string{home}
	for _, p := range slices.Compact(binds) {
		if slices.ContainsFunc(kept, func(k string) bool { return under(p, k) || under(k, p) }) {
			continue
		}
		kept = append(kept, p)
		add(bkRoot{Path: p, Store: path.Join(base, "dados", safePath(p))})
	}
	return roots, skip, nil
}

func (b *backup) installed() []string {
	out := []string{}
	es, _ := os.ReadDir(b.apps.dir)
	for _, e := range es {
		if e.IsDir() && reApp.MatchString(e.Name()) && b.apps.exists(e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out
}

func (b *backup) listApps(r *http.Request) (any, error) {
	disks, err := b.scan()
	if err != nil {
		return nil, err
	}
	type view struct {
		Name  string   `json:"name"`
		Title string   `json:"title"`
		Paths []string `json:"paths"`
		Skip  []bkSkip `json:"skip"`
		Error string   `json:"error,omitempty"`
	}
	out := []view{}
	for _, n := range b.installed() {
		v := view{Name: n, Title: b.apps.meta(n).Title, Paths: []string{}, Skip: []bkSkip{}}
		roots, skip, err := b.appRoots(n, r.URL.Query().Get("disk"), disks)
		if err != nil {
			v.Error = err.Error()
		}
		for _, x := range roots {
			if x.Volume != "" {
				v.Paths = append(v.Paths, "volume "+x.Volume)
			} else {
				v.Paths = append(v.Paths, x.Path)
			}
		}
		v.Skip = append(v.Skip, skip...)
		out = append(out, v)
	}
	return out, nil
}

// checkFolder confere uma pasta escolhida e devolve o caminho real dela.
func checkFolder(p string, disk string, disks []*blk) (string, error) {
	p, err := cleanPath(p)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", bad("não encontrei a pasta %s", p)
	}
	if st, err := os.Stat(real); err != nil || !st.IsDir() {
		return "", bad("%s não é uma pasta", p)
	}
	for _, d := range []string{"/proc", "/sys", "/dev", "/run", "/var/lib/docker"} {
		if real == "/" || under(real, d) && !strings.HasPrefix(real, "/run/media/") {
			return "", bad("%s é do sistema e não pode entrar no backup; escolha pastas menores, como /home", real)
		}
	}
	if sameDisk(disks, real, disk) {
		return "", bad("a pasta %s já fica no disco ou computador que guarda o backup. Se ele estragar, as duas cópias se perdem; escolha outro lugar ou tire essa pasta", real)
	}
	return real, nil
}

// ---- configuração ----

func (b *backup) status(*http.Request) (any, error) {
	disks, err := b.candidates()
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	_, next := b.conf.slots(time.Now())
	out := map[string]any{"config": b.conf, "disks": disks, "history": append([]bkResult{}, b.state.History...), "zone": time.Now().Format("-07:00")}
	if b.conf.Enabled && !next.IsZero() {
		out["next"] = next
	}
	if b.busy != "" {
		out["running"] = map[string]any{"kind": b.busy, "job": b.job, "phase": b.phase, "files": b.prog.files.Load(), "bytes": b.prog.bytes.Load(), "total": b.prog.total.Load()}
	}
	return out, nil
}

func (b *backup) save(r *http.Request) (any, error) {
	var in bkConfig
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if _, _, err := parseClock(in.Time); err != nil {
		return nil, err
	}
	slices.Sort(in.Days)
	in.Days = slices.Compact(in.Days)
	if len(in.Days) == 0 || in.Days[0] < 0 || in.Days[len(in.Days)-1] > 6 {
		return nil, bad("escolha pelo menos um dia da semana")
	}
	if in.Keep < 1 || in.Keep > 365 {
		return nil, bad("guarde entre 1 e 365 versões")
	}
	b.mu.Lock()
	old := b.conf
	b.mu.Unlock()
	// Um disco desconectado pode continuar escolhido, mas não ser escolhido agora.
	cands, err := b.candidates()
	if err != nil {
		return nil, err
	}
	if i := slices.IndexFunc(cands, func(d bkDisk) bool { return d.UUID == in.Disk }); i >= 0 {
		in.Name = cands[i].Title
	} else if in.Disk != "" && in.Disk == old.Disk {
		in.Name = old.Name
	} else {
		return nil, bad("escolha onde guardar o backup")
	}
	disks, err := b.scan()
	if err != nil {
		return nil, err
	}
	folders := []string{}
	for _, f := range in.Folders {
		real := f
		// Uma pasta que já estava na lista pode estar com o disco desligado.
		if !slices.Contains(old.Folders, f) || exists(f) {
			if real, err = checkFolder(f, in.Disk, disks); err != nil {
				return nil, err
			}
		}
		for _, o := range folders {
			a, c := strings.ToLower(safePath(o)), strings.ToLower(safePath(real))
			if real != o && (under(a, c) || under(c, a)) {
				return nil, bad("%s e %s estão uma dentro da outra; deixe só a de fora", o, real)
			}
		}
		if !slices.Contains(folders, real) {
			folders = append(folders, real)
		}
	}
	in.Folders = folders
	names := []string{}
	for _, a := range in.Apps {
		if !reApp.MatchString(a) {
			return nil, bad("aplicativo inválido")
		}
		names = append(names, a)
	}
	in.Apps = names
	if len(in.Folders) == 0 && len(in.Apps) == 0 && !in.AllApps {
		return nil, bad("escolha pelo menos uma pasta ou aplicativo")
	}
	j, err := json.MarshalIndent(in, "", " ")
	if err != nil {
		return nil, err
	}
	// Ligar o automático ou mudar o horário não dispara o horário que já passou.
	if !old.Enabled || old.Time != in.Time || !slices.Equal(old.Days, in.Days) {
		if err := b.setState(func(s *bkState) { s.Slot = time.Now() }); err != nil {
			return nil, err
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := writeAtomic(b.confFile(), j, 0o600); err != nil {
		return nil, err
	}
	b.conf = in
	return nil, nil
}

// ---- fazer o backup ----

// setName identifica este servidor dentro do disco. O código evita que uma
// instalação nova, com o mesmo nome, misture as cópias dela com as da antiga.
func setName() string {
	host, _ := os.Hostname()
	id, _ := os.ReadFile("/etc/machine-id")
	h := sha256.Sum256(append([]byte("painel-linux backup "), id...))
	if host = safeName(host); host == "" {
		host = "servidor"
	}
	return fmt.Sprintf("%s-%x", host, h[:3])
}

// begin reserva a vez: só há um backup ou restauração por vez.
func (b *backup) begin(kind string) (context.Context, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.busy != "" {
		return nil, &httpError{409, "já existe um backup ou restauração em andamento"}
	}
	ctx, cancel := context.WithCancel(context.Background())
	b.busy, b.cancel, b.phase = kind, cancel, "Preparando"
	b.prog.files.Store(0)
	b.prog.bytes.Store(0)
	b.prog.total.Store(0)
	return ctx, nil
}

func (b *backup) setPhase(j *job, p string) {
	b.mu.Lock()
	b.phase = p
	b.mu.Unlock()
	j.logf("%s", p)
}

// launch roda uma tarefa, com histórico e aviso no fim.
func (b *backup) launch(ctx context.Context, title string, res bkResult, fn func(*job, *bkResult) error) (any, error) {
	res.Started = time.Now()
	if err := b.setState(func(s *bkState) { r := res; s.Running = &r }); err != nil {
		b.end()
		return nil, err
	}
	out := b.jobs.start(title, func(j *job) error {
		defer b.end()
		err := fn(j, &res)
		res.Finished = time.Now()
		switch {
		case err != nil && ctx.Err() != nil:
			res.Status, res.Message = "canceled", "Cancelado."
			err = errors.New("cancelado")
		case err != nil:
			res.Status, res.Message = "error", err.Error()
		case res.Status == "":
			res.Status = "ok"
		}
		b.record(res)
		return err
	})
	b.mu.Lock()
	b.job = out["job"]
	b.mu.Unlock()
	return out, nil
}

func (b *backup) end() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cancel != nil {
		b.cancel()
	}
	b.busy, b.job, b.phase, b.cancel = "", "", "", nil
}

func (b *backup) blocked() bool { return b.updating != nil && b.updating() }

var errUpdating = &httpError{409, "há uma atualização em andamento; espere ela terminar"}

func (b *backup) runNow(*http.Request) (any, error) {
	if b.blocked() {
		return nil, errUpdating
	}
	return b.start(false)
}

func (b *backup) stop(*http.Request) (any, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cancel == nil {
		return nil, bad("não há nada em andamento")
	}
	b.cancel()
	b.phase = "Cancelando"
	return nil, nil
}

func (b *backup) start(auto bool) (any, error) {
	b.mu.Lock()
	c := b.conf
	b.mu.Unlock()
	if c.Disk == "" {
		return nil, bad("escolha antes o disco e o que entra no backup")
	}
	ctx, err := b.begin("backup")
	if err != nil {
		return nil, err
	}
	if auto {
		if err := b.setState(func(s *bkState) { s.Slot = time.Now() }); err != nil {
			b.end()
			return nil, err
		}
	}
	return b.launch(ctx, "Fazer backup", bkResult{Kind: "backup", Auto: auto}, func(j *job, res *bkResult) error {
		v, err := b.run(ctx, j, c)
		if err != nil {
			return err
		}
		res.Message = fmt.Sprintf("%d arquivos, %s no total e %s copiados agora.", v.Files, human(v.Bytes), human(v.Copied))
		if n := len(v.Warnings) + v.WarnMore; n > 0 {
			res.Status, res.Warnings = "warn", v.Warnings
			if v.WarnMore > 0 {
				res.Warnings = append(res.Warnings, fmt.Sprintf("e mais %d avisos", v.WarnMore))
			}
		}
		return nil
	})
}

func (b *backup) run(ctx context.Context, j *job, c bkConfig) (v *bkVersion, err error) {
	h, err := b.hold(c.Disk)
	if err != nil {
		return nil, err
	}
	defer b.drop(h)
	set, err := openSet(h.root, setName(), true)
	if err != nil {
		return nil, onDisk(err)
	}
	defer set.root.Close()
	j.logf("Disco de backup: %s (%s)", c.Name, h.dir)
	host, _ := os.Hostname()
	r, err := newRun(ctx, set, host, j.logf, &b.prog)
	if err != nil {
		return nil, err
	}
	r.avoid = []string{b.storage.dockerRoot()}
	defer func() {
		if err != nil {
			// Deixa o disco como estava. Se ele sumiu, isso fica para a próxima vez.
			_ = set.recover()
		}
	}()
	if f, err := set.root.Create("LEIA-ME.txt"); err == nil {
		_, _ = f.WriteString(bkReadme)
		f.Close()
	}
	if n, err := set.prune(c.Keep); err != nil {
		return nil, err
	} else if n > 0 {
		j.logf("Versões antigas apagadas: %d", n)
	}

	disks, err := b.scan()
	if err != nil {
		return nil, err
	}
	names := c.Apps
	if c.AllApps {
		names = b.installed()
	}
	type unit struct {
		app   string
		roots []bkRoot
		err   error
	}
	var units []unit
	for _, n := range names {
		u := unit{app: n}
		if !b.apps.exists(n) {
			u.err = errors.New("o aplicativo não está mais instalado")
		} else {
			r.v.Titles[n] = b.apps.meta(n).Title
			u.roots, _, u.err = b.appRoots(n, c.Disk, disks)
		}
		for _, x := range u.roots {
			if u.err == nil {
				u.err = b.storage.away(x.Path)
			}
		}
		if u.err != nil {
			u.roots = nil
		}
		if u.err != nil && r.prev != nil {
			// Mantém o que já existe deste aplicativo no backup.
			u.roots = nil
			for _, x := range r.prev.Roots {
				if x.App == n {
					u.roots = append(u.roots, x)
				}
			}
			r.v.Titles[n] = r.prev.Titles[n]
		}
		units = append(units, u)
	}
	for _, f := range c.Folders {
		u := unit{roots: []bkRoot{{Path: f, Store: path.Join(bkFolders, safePath(f))}}}
		if sameDisk(disks, f, c.Disk) {
			u.err = errors.New("esta pasta fica no próprio disco de backup")
		} else {
			u.err = b.storage.away(f)
		}
		units = append(units, u)
	}

	b.setPhase(j, "Conferindo o que mudou")
	r.count = true
	for _, u := range units {
		for _, x := range u.roots {
			if u.err == nil {
				if err := r.add(x); err != nil {
					return nil, err
				}
			}
		}
	}
	r.count = false
	b.prog.total.Store(r.need)
	// Folga para as listas e para o que mudar durante a cópia.
	room := r.need + r.need/100 + 16<<20
	if _, _, free := usage(h.dir); uint64(room) > free {
		return nil, fmt.Errorf("falta espaço no disco de backup: são necessários %s e há %s livres. Guarde menos versões ou libere espaço", human(room), human(int64(free)))
	}
	j.logf("A copiar: %s", human(r.need))

	for _, u := range units {
		title := "Copiando " + u.app
		if u.app == "" {
			title = "Copiando " + u.roots[0].Path
		}
		if u.err != nil {
			if len(u.roots) == 0 {
				r.warn("aplicativo %s: %v", u.app, u.err)
			}
			for _, x := range u.roots {
				if err := r.keep(x, u.err); err != nil {
					return nil, err
				}
			}
			continue
		}
		b.setPhase(j, title)
		if u.app != "" {
			err = b.copyApp(ctx, j, r, u.app, u.roots)
		} else {
			err = r.add(u.roots[0])
		}
		if err != nil {
			return nil, err
		}
	}
	b.setPhase(j, "Terminando de gravar")
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := r.finish(); err != nil {
		return nil, err
	}
	v = r.v
	// Daqui em diante a versão está completa: uma falha ao limpar não a invalida.
	if _, perr := set.prune(c.Keep); perr != nil {
		r.warn("não consegui apagar versões antigas: %v", perr)
	}
	j.logf("Pronto: %d arquivos, %s no total, %s copiados agora.", v.Files, human(v.Bytes), human(v.Copied))
	return v, nil
}

// copyApp para o aplicativo durante a cópia: um banco de dados copiado enquanto
// grava pode não abrir depois.
func (b *backup) copyApp(ctx context.Context, j *job, r *bkRun, name string, roots []bkRoot) error {
	skip := func(why error) error {
		for _, x := range roots {
			if err := r.keep(x, why); err != nil {
				return err
			}
		}
		return nil
	}
	for try := 0; ; try++ {
		err := b.apps.lock(name)
		if err == nil {
			break
		}
		if try >= 24 {
			return skip(err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
	defer b.apps.unlock(name)
	svcs, err := b.apps.running(name)
	if err == nil && len(svcs) > 0 {
		err = b.stopApp(j, name, svcs)
	}
	if err != nil {
		if serr := b.startApps(j); serr != nil {
			r.warn("%v", serr)
		}
		return skip(fmt.Errorf("não consegui parar o aplicativo para copiar: %w", err))
	}
	var cerr error
	for _, x := range roots {
		if cerr = r.add(x); cerr != nil {
			break
		}
	}
	if err := b.startApps(j); err != nil {
		r.warn("%v", err)
	}
	return cerr
}

func (b *backup) stopApp(j *job, name string, svcs []string) error {
	// Grava antes de parar: se o painel cair agora, ele religa ao voltar.
	if err := b.setState(func(s *bkState) {
		if s.Stopped == nil {
			s.Stopped = map[string][]string{}
		}
		s.Stopped[name] = svcs
	}); err != nil {
		return err
	}
	return b.apps.compose(j, name, "stop")
}

// startApps liga de novo os aplicativos que o backup parou.
func (b *backup) startApps(j *job) error {
	b.mu.Lock()
	todo := map[string][]string{}
	for k, v := range b.state.Stopped {
		todo[k] = v
	}
	b.mu.Unlock()
	var fail error
	for name, svcs := range todo {
		if b.apps.exists(name) {
			if err := b.apps.compose(j, name, append([]string{"start"}, svcs...)...); err != nil {
				fail = errors.Join(fail, fmt.Errorf("o aplicativo %s foi parado para a cópia e não ligou de novo: %w", name, err))
				continue
			}
		}
		if err := b.setState(func(s *bkState) { delete(s.Stopped, name) }); err != nil {
			fail = errors.Join(fail, err)
		}
	}
	return fail
}

const bkReadme = "Backup feito pelo Painel Linux.\r\n\r\n" +
	"A pasta \"atual\" tem os arquivos da cópia mais recente e pode ser aberta em qualquer computador.\r\n" +
	"\"anteriores\" e \"versoes\" guardam as versões mais antigas. Para voltar a uma delas, use a tela Backup do painel.\r\n" +
	"Não mude nem apague nada aqui dentro: isso estraga as cópias.\r\n"

// ---- versões e restauração ----

// open abre o backup de um servidor em um disco. close precisa ser chamado.
func (b *backup) open(uuid, set string) (*bkSet, func(), error) {
	h, err := b.hold(uuid)
	if err != nil {
		return nil, nil, err
	}
	s, err := openSet(h.root, set, false)
	if err != nil {
		b.drop(h)
		return nil, nil, &httpError{404, "não encontrei este backup no disco"}
	}
	return s, func() { s.root.Close(); b.drop(h) }, nil
}

func (b *backup) versions(r *http.Request) (any, error) {
	h, err := b.hold(r.URL.Query().Get("disk"))
	if err != nil {
		return nil, err
	}
	defer b.drop(h)
	type view struct {
		Set      string       `json:"set"`
		Host     string       `json:"host"`
		Mine     bool         `json:"mine"`
		Error    string       `json:"error,omitempty"`
		Versions []*bkVersion `json:"versions"`
	}
	out := []view{}
	l, err := dirNames(h.root, bkTop)
	if err != nil {
		return nil, fileError(err)
	}
	for _, n := range l {
		s, err := openSet(h.root, n, false)
		if err != nil {
			continue
		}
		v := view{Set: n, Host: n, Mine: n == setName(), Versions: []*bkVersion{}}
		vs, err := s.versions()
		s.root.Close()
		if err != nil {
			v.Error = err.Error()
		}
		slices.Reverse(vs)
		for _, x := range vs {
			x.Users, x.Groups = nil, nil
			v.Host = x.Host
			v.Versions = append(v.Versions, x)
		}
		if len(v.Versions) > 0 || v.Error != "" {
			out = append(out, v)
		}
	}
	return out, nil
}

func findVersion(s *bkSet, id string, root int) (*bkVersion, error) {
	vs, err := s.versions()
	if err != nil {
		return nil, err
	}
	for _, v := range vs {
		if v.ID == id {
			if root < 0 || root >= len(v.Roots) {
				return nil, bad("item inválido")
			}
			return v, nil
		}
	}
	return nil, &httpError{404, "esta versão não existe mais"}
}

func (b *backup) browse(r *http.Request) (any, error) {
	q := r.URL.Query()
	root, err := strconv.Atoi(q.Get("root"))
	if err != nil {
		return nil, bad("item inválido")
	}
	s, done, err := b.open(q.Get("disk"), q.Get("set"))
	if err != nil {
		return nil, err
	}
	defer done()
	v, err := findVersion(s, q.Get("version"), root)
	if err != nil {
		return nil, err
	}
	return s.browse(v, root, q.Get("path"))
}

func (b *backup) restore(r *http.Request) (any, error) {
	var in restoreReq
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if b.blocked() {
		return nil, errUpdating
	}
	ctx, err := b.begin("restore")
	if err != nil {
		return nil, err
	}
	s, done, err := b.open(in.Disk, in.Set)
	if err != nil {
		b.end()
		return nil, err
	}
	v, err := findVersion(s, in.Version, in.Root)
	if err != nil {
		done()
		b.end()
		return nil, err
	}
	title := "Restaurar " + v.Titles[in.App]
	if in.App == "" {
		title = "Restaurar " + filepath.Join(v.Roots[in.Root].Path, in.Path)
	}
	out, err := b.launch(ctx, title, bkResult{Kind: "restore"}, func(j *job, res *bkResult) error {
		defer done()
		b.setPhase(j, title)
		if in.App != "" {
			res.Message = title + ": pronto."
			return b.restoreApp(ctx, j, s, v, in.App)
		}
		where, err := b.restoreFolder(ctx, j, s, v, in)
		res.Message = "Restaurado em " + where
		return err
	})
	if err != nil {
		done()
	}
	return out, err
}
