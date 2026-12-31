// Painel Linux: painel web para gerenciar Docker e discos em Debian e derivados.
package main

import (
	"crypto/rand"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

//go:embed web
var webFS embed.FS

var version = "dev"

// runID muda a cada início do painel: é como a tela sabe que ele voltou.
var runID = rand.Text()

type server struct {
	auth      *auth
	terminals *terminals
	docker    *docker
	jobs      *jobs
	apps      *apps
	catalog   *catalog
	storage   *storage
	system    *system
	files     *files
	ports     *ports
	shares    *shares
	accounts  *accounts
	alerts    *alerts
	updates   *updates
	power     *power
	backup    *backup
	network   *network
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func main() {
	dataDir := env("PAINEL_DATA", "/var/lib/painel-linux")
	confFile := env("PAINEL_CONFIG", "/etc/default/painel-linux")
	cmd := ""
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	switch cmd {
	case "":
	case helperArg:
		helperMain()
		return
	case "version":
		fmt.Println(version)
		return
	case "porta":
		if err := portCommand(confFile, dataDir, os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "Erro:", err)
			os.Exit(1)
		}
		return
	case "porta-livre": // usado na instalação para escolher a primeira porta
		b, err := firstFree("", defaultPort)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(b.port)
		return
	case "codigo", "redefinir-senha":
		fmt.Println("O painel agora usa os usuários do Linux: entre com o mesmo usuário e senha do servidor.")
		fmt.Println("Para trocar uma senha: sudo passwd USUARIO")
		return
	default:
		fmt.Fprintln(os.Stderr, "uso: painel-linux [version | porta [NÚMERO]]")
		os.Exit(2)
	}

	if err := os.MkdirAll(filepath.Join(dataDir, "apps"), 0o700); err != nil {
		log.Fatal(err)
	}
	if _, err := exec.LookPath("unix_chkpwd"); err != nil {
		log.Fatal("falta o programa unix_chkpwd (pacote libpam-modules-bin), que confere as senhas do Linux")
	}
	s := &server{auth: newAuth(), terminals: newTerminals(), docker: newDocker(env("PAINEL_DOCKER_SOCKET", "/var/run/docker.sock")), jobs: newJobs(), system: newSystem()}
	s.apps = &apps{dir: filepath.Join(dataDir, "apps"), jobs: s.jobs, docker: s.docker, busy: map[string]bool{}}
	s.catalog = newCatalog(filepath.Join(dataDir, "catalog.json"), env("PAINEL_CATALOG_URL", defaultCatalogURL))
	s.storage = &storage{fstab: env("PAINEL_FSTAB", "/etc/fstab"), allowLoop: os.Getenv("PAINEL_ALLOW_LOOP") == "1", docker: s.docker, jobs: s.jobs, state: filepath.Join(dataDir, "discos.json"), busy: s.apps.working}

	s.files = newFiles(s.auth.user, s.jobs)
	s.shares = newShares(dataDir, s.files, s.jobs)
	s.storage.release = s.shares.release
	s.network = newNetwork(dataDir, s.storage, s.jobs)
	s.storage.network = s.network
	s.files.down = s.network.down
	s.accounts = &accounts{auth: s.auth, docker: s.docker}

	s.alerts = newAlerts(dataDir, func() string { return s.system.snapshot().Hostname })
	go s.alerts.run()
	newWatcher(s.alerts, s.storage, s.apps, s.docker).run()

	s.updates = newUpdates(dataDir, env("PAINEL_UPDATE_URL", defaultUpdateURL), s.jobs, newAppUpdates(s.apps))
	s.power = newPower(s.jobs, s.updates)
	s.updates.power = s.power
	s.apps.changed = s.updates.apps.again
	s.backup = newBackup(dataDir, s.apps, s.docker, s.storage, s.jobs)
	s.storage.backingUp = s.backup.uses
	s.backup.notify = s.alerts.notify
	s.backup.network = s.network
	go s.storage.follow()
	go s.network.follow()
	s.backup.updating = func() bool { return s.updates.task().State == "running" }

	s.ports = newPorts(s.auth, s.apps, confFile, dataDir)
	s.apps.panelPort = s.ports.current
	if err := s.ports.open(env("PAINEL_ADDR", ":"+strconv.Itoa(defaultPort))); err != nil {
		log.Fatal(err)
	}
	go s.updates.loop()
	go s.backup.loop()
	srv := &http.Server{Handler: s.routes(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-quit
		s.terminals.closeAll()
		os.Exit(0)
	}()
	log.Printf("Painel Linux %s na porta %d", version, s.ports.current())
	log.Fatal(s.ports.run(srv, os.Getenv("PAINEL_CERT"), os.Getenv("PAINEL_KEY")))
}

// httpError é um erro com mensagem pronta para mostrar ao usuário.
type httpError struct {
	code int
	msg  string
}

func (e *httpError) Error() string { return e.msg }

func bad(format string, a ...any) error { return &httpError{400, fmt.Sprintf(format, a...)} }

type access int

const (
	anyUser access = iota
	dockerUser
	adminUser
)

type handler func(r *http.Request) (any, error)

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func wrap(h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		v, err := h(r)
		if err != nil {
			code := 500
			var he *httpError
			if errors.As(err, &he) {
				code = he.code
			}
			writeJSON(w, code, map[string]string{"error": err.Error()})
			return
		}
		if v == nil {
			v = map[string]bool{"ok": true}
		}
		writeJSON(w, 200, v)
	}
}

func decode(r *http.Request, v any) error {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		return bad("dados inválidos")
	}
	return nil
}

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	open := func(p string, h handler) { mux.HandleFunc(p, wrap(h)) }
	// Tudo fora de status e login exige o token de sessão. O token vai no
	// cabeçalho Authorization, e não em cookie: cookies são compartilhados entre
	// portas do mesmo servidor e seriam enviados aos apps instalados.
	//
	// Cada rota diz quem pode usá-la, seguindo o que a conta pode no Linux: anyUser
	// é qualquer conta, dockerUser quem acessa o Docker e adminUser quem tem sudo.
	guard := func(p string, need access, next http.HandlerFunc) {
		mux.HandleFunc(p, func(w http.ResponseWriter, r *http.Request) {
			u := s.auth.user(r)
			if u == nil {
				writeJSON(w, 401, map[string]string{"error": "sessão expirada, entre novamente"})
				return
			}
			if need == adminUser && !u.Admin {
				writeJSON(w, 403, map[string]string{"error": "o usuário " + u.Name + " não tem permissão de administrador (sudo) neste servidor"})
				return
			}
			if need == dockerUser && !u.canDocker(s.docker.socket) {
				writeJSON(w, 403, map[string]string{"error": "o usuário " + u.Name + " não tem acesso ao Docker neste servidor (grupo docker ou sudo)"})
				return
			}
			if r.Method != http.MethodGet && !strings.HasPrefix(r.URL.Path, "/api/terminal") {
				log.Printf("ação: %s %s por %s de %s", r.Method, r.URL.Path, u.Name, r.RemoteAddr)
			}
			next(w, r)
		})
	}
	priv := func(p string, need access, h handler) { guard(p, need, wrap(h)) }

	open("GET /api/status", func(*http.Request) (any, error) {
		return map[string]any{"version": version, "run": runID}, nil
	})
	open("POST /api/login", s.auth.login)
	priv("POST /api/logout", anyUser, s.auth.logout)
	priv("GET /api/me", anyUser, func(r *http.Request) (any, error) {
		u := s.auth.user(r)
		if u == nil {
			return nil, &httpError{401, "sessão expirada, entre novamente"}
		}
		return map[string]any{"user": u.Name, "home": u.Home, "admin": u.Admin, "docker": u.canDocker(s.docker.socket)}, nil
	})
	guard("POST /api/terminal", anyUser, s.openTerminal)
	priv("POST /api/terminal/{id}/input", anyUser, s.terminals.input)
	priv("POST /api/terminal/{id}/resize", anyUser, s.terminals.resize)

	priv("GET /api/system", anyUser, func(*http.Request) (any, error) { return s.system.snapshot(), nil })
	priv("GET /api/jobs/{id}", anyUser, s.jobs.get)
	priv("GET /api/ports/free", anyUser, freePort)
	priv("GET /api/port", anyUser, s.ports.state)
	priv("POST /api/port", adminUser, s.ports.change)
	priv("DELETE /api/port", adminUser, s.ports.cancel)
	open("POST /api/port/confirm", s.ports.confirm) // vale o código da troca

	priv("GET /api/docker/info", dockerUser, s.docker.info)
	priv("GET /api/docker/containers", dockerUser, s.docker.containers)
	priv("GET /api/docker/stats", dockerUser, s.docker.stats)
	priv("GET /api/docker/containers/{id}/logs", dockerUser, s.docker.logs)
	priv("POST /api/docker/containers/{id}/{action}", dockerUser, s.docker.containerAction)
	priv("DELETE /api/docker/containers/{id}", dockerUser, s.docker.removeContainer)
	priv("GET /api/docker/images", dockerUser, s.docker.images)
	priv("DELETE /api/docker/images", dockerUser, s.docker.removeImage)
	priv("POST /api/docker/images/prune", dockerUser, s.docker.pruneImages)
	priv("POST /api/docker/images/pull", dockerUser, s.pullImage)
	priv("GET /api/docker/volumes", dockerUser, s.docker.volumes)
	priv("DELETE /api/docker/volumes/{name}", dockerUser, s.docker.removeVolume)

	priv("GET /api/catalog", anyUser, s.catalog.get)
	priv("POST /api/catalog/refresh", dockerUser, s.catalog.update)
	priv("GET /api/apps", dockerUser, s.apps.list)
	priv("POST /api/apps", dockerUser, s.apps.install)
	priv("GET /api/apps/{name}", dockerUser, s.apps.get)
	priv("PUT /api/apps/{name}", dockerUser, s.apps.edit)
	priv("DELETE /api/apps/{name}", dockerUser, s.apps.remove)
	priv("POST /api/apps/{name}/{action}", dockerUser, s.apps.action)

	priv("GET /api/storage", anyUser, s.storage.list)
	priv("GET /api/storage/{disk}/smart", adminUser, s.storage.smart)
	priv("POST /api/storage/mount", adminUser, s.storage.mount)
	priv("POST /api/storage/unmount", adminUser, s.storage.unmount)
	priv("POST /api/storage/automount", adminUser, s.storage.automount)
	priv("POST /api/storage/format", adminUser, s.storage.format)
	priv("POST /api/storage/eject", adminUser, s.storage.eject)
	priv("POST /api/storage/rescan", adminUser, s.storage.rescan)
	priv("GET /api/storage/absent", anyUser, s.storage.absentView)
	priv("POST /api/storage/forget", adminUser, s.storage.forget)

	priv("GET /api/files/places", anyUser, s.files.places)
	priv("GET /api/files", anyUser, s.files.list)
	priv("GET /api/files/entry", anyUser, s.files.entry)
	priv("GET /api/files/usage", anyUser, s.files.usage)
	priv("GET /api/files/text", anyUser, s.files.text)
	priv("POST /api/files/mkdir", anyUser, s.files.change("mkdir"))
	priv("POST /api/files/rename", anyUser, s.files.change("rename"))
	priv("POST /api/files/chmod", anyUser, s.files.change("chmod"))
	priv("POST /api/files/transfer", anyUser, s.files.transfer)
	priv("POST /api/files/delete", anyUser, s.files.remove)
	priv("GET /api/files/trash", anyUser, s.files.trash)
	priv("POST /api/files/trash/restore", anyUser, s.files.trashJob("trash-restore", "Restaurar da lixeira"))
	priv("POST /api/files/trash/purge", anyUser, s.files.trashJob("trash-purge", "Excluir de vez"))
	guard("GET /api/files/search", anyUser, s.files.search)
	priv("POST /api/files/unzip", anyUser, s.files.unzip)
	priv("POST /api/files/ticket", anyUser, s.files.ticket)
	guard("PUT /api/files/content", anyUser, s.files.upload)
	// Links, imagens e vídeos não enviam o token: aqui vale o ticket, que só
	// quem tem sessão consegue e que confere a sessão de novo a cada uso.
	mux.HandleFunc("GET /api/files/raw/{ticket}/{name}", s.files.raw)

	priv("POST /api/password", anyUser, s.accounts.change)
	priv("GET /api/users", adminUser, s.accounts.list)
	priv("POST /api/users", adminUser, s.accounts.create)
	priv("POST /api/users/{name}/password", adminUser, s.accounts.reset)

	priv("GET /api/shares", adminUser, s.shares.list)
	priv("GET /api/shares/options", adminUser, s.shares.options)
	priv("POST /api/shares/install", adminUser, s.shares.install)
	priv("POST /api/shares", adminUser, s.shares.save)
	priv("DELETE /api/shares/{name}", adminUser, s.shares.remove)

	priv("GET /api/network", adminUser, s.network.view)
	priv("POST /api/network/install", adminUser, s.network.install)
	priv("POST /api/network/shares", adminUser, s.network.browse)
	priv("POST /api/network", adminUser, func(r *http.Request) (any, error) {
		var in netReq
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		u := s.auth.user(r)
		if u == nil {
			return nil, &httpError{401, "sessão expirada, entre novamente"}
		}
		return s.network.put(u.Name, in)
	})
	priv("POST /api/network/{id}/connect", adminUser, s.network.retry)
	priv("DELETE /api/network/{id}", adminUser, s.network.remove)

	priv("GET /api/alerts", adminUser, s.alerts.view)
	priv("PUT /api/alerts", adminUser, s.alerts.set)
	priv("POST /api/alerts/telegram/start", adminUser, s.alerts.telegramStart)
	priv("GET /api/alerts/telegram/chats", adminUser, s.alerts.telegramChats)
	priv("POST /api/alerts/telegram", adminUser, s.alerts.telegramFinish)
	priv("POST /api/alerts/email", adminUser, s.alerts.emailSave)
	priv("POST /api/alerts/{channel}/test", adminUser, s.alerts.test)
	priv("DELETE /api/alerts/{channel}", adminUser, s.alerts.disconnect)

	priv("GET /api/power", adminUser, s.power.state)
	priv("POST /api/power", adminUser, s.power.set)
	priv("DELETE /api/power", adminUser, s.power.cancel)

	priv("GET /api/updates", adminUser, s.updates.state)
	priv("POST /api/updates/check", adminUser, s.updates.check)
	priv("GET /api/updates/task", adminUser, s.updates.taskLog)
	priv("POST /api/updates/panel", adminUser, s.updates.updatePanel)
	priv("POST /api/updates/system", adminUser, s.updates.updateSystem)
	priv("GET /api/updates/apps", dockerUser, s.updates.apps.state)
	priv("POST /api/updates/apps", dockerUser, s.updates.apps.check)

	priv("GET /api/backup", adminUser, s.backup.status)
	priv("PUT /api/backup", adminUser, s.backup.save)
	priv("GET /api/backup/apps", adminUser, s.backup.listApps)
	priv("POST /api/backup/run", adminUser, s.backup.runNow)
	priv("DELETE /api/backup/run", adminUser, s.backup.stop)
	priv("GET /api/backup/versions", adminUser, s.backup.versions)
	priv("GET /api/backup/browse", adminUser, s.backup.browse)
	priv("POST /api/backup/restore", adminUser, s.backup.restore)

	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 404, map[string]string{"error": "rota não encontrada"})
	})
	sub, _ := fs.Sub(webFS, "web")
	mux.Handle("/", http.FileServerFS(sub))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		// O xterm.js cria folhas de estilo pela página, por isso o unsafe-inline.
		h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-cache")
		mux.ServeHTTP(w, r)
	})
}

// freePort devolve a primeira porta TCP livre a partir de ?start=.
func freePort(r *http.Request) (any, error) {
	start, err := strconv.Atoi(r.URL.Query().Get("start"))
	if err != nil || start < 1 || start > 65535 {
		return nil, bad("porta inválida")
	}
	for p := start; p < start+200 && p <= 65535; p++ {
		l, err := net.Listen("tcp", ":"+strconv.Itoa(p))
		if err == nil {
			l.Close()
			return map[string]int{"port": p}, nil
		}
	}
	return nil, bad("nenhuma porta livre perto de %d", start)
}
