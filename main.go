// Painel Linux: painel web para gerenciar Docker e discos em Debian e derivados.
package main

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

//go:embed web
var webFS embed.FS

var version = "dev"

type server struct {
	auth    *auth
	docker  *docker
	jobs    *jobs
	apps    *apps
	catalog *catalog
	storage *storage
	system  *system
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func main() {
	dataDir := env("PAINEL_DATA", "/var/lib/painel-linux")
	cmd := ""
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	switch cmd {
	case "":
	case "version":
		fmt.Println(version)
		return
	case "codigo":
		code, err := os.ReadFile(filepath.Join(dataDir, "setup-code"))
		if errors.Is(err, fs.ErrNotExist) {
			fmt.Println("O painel já tem senha (ou ainda não iniciou). Para trocar: sudo painel-linux redefinir-senha")
			return
		}
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(string(code))
		return
	case "redefinir-senha":
		if err := os.Remove(filepath.Join(dataDir, "auth.json")); err != nil && !errors.Is(err, fs.ErrNotExist) {
			log.Fatal(err)
		}
		fmt.Println("Senha apagada. Agora execute:")
		fmt.Println("  sudo systemctl restart painel-linux && sleep 2 && sudo painel-linux codigo")
		return
	default:
		fmt.Fprintln(os.Stderr, "uso: painel-linux [version|codigo|redefinir-senha]")
		os.Exit(2)
	}

	if err := os.MkdirAll(filepath.Join(dataDir, "apps"), 0o700); err != nil {
		log.Fatal(err)
	}
	a, err := newAuth(dataDir)
	if err != nil {
		log.Fatal(err)
	}
	s := &server{auth: a, docker: newDocker(env("PAINEL_DOCKER_SOCKET", "/var/run/docker.sock")), jobs: newJobs(), system: newSystem()}
	s.apps = &apps{dir: filepath.Join(dataDir, "apps"), jobs: s.jobs, docker: s.docker, busy: map[string]bool{}}
	s.catalog = newCatalog(filepath.Join(dataDir, "catalog.json"), env("PAINEL_CATALOG_URL", defaultCatalogURL))
	s.storage = &storage{fstab: env("PAINEL_FSTAB", "/etc/fstab"), allowLoop: os.Getenv("PAINEL_ALLOW_LOOP") == "1", docker: s.docker, jobs: s.jobs}

	srv := &http.Server{Addr: env("PAINEL_ADDR", ":8088"), Handler: s.routes(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	log.Printf("Painel Linux %s em %s", version, srv.Addr)
	cert, key := os.Getenv("PAINEL_CERT"), os.Getenv("PAINEL_KEY")
	if cert != "" && key != "" {
		log.Fatal(srv.ListenAndServeTLS(cert, key))
	}
	log.Fatal(srv.ListenAndServe())
}

// httpError é um erro com mensagem pronta para mostrar ao usuário.
type httpError struct {
	code int
	msg  string
}

func (e *httpError) Error() string { return e.msg }

func bad(format string, a ...any) error { return &httpError{400, fmt.Sprintf(format, a...)} }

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
	// Tudo fora de status/setup/login exige o token de sessão. O token vai no
	// cabeçalho Authorization, e não em cookie: cookies são compartilhados entre
	// portas do mesmo servidor e seriam enviados aos apps instalados.
	priv := func(p string, h handler) {
		next := wrap(h)
		mux.HandleFunc(p, func(w http.ResponseWriter, r *http.Request) {
			if !s.auth.valid(r) {
				writeJSON(w, 401, map[string]string{"error": "sessão expirada, entre novamente"})
				return
			}
			if r.Method != http.MethodGet {
				log.Printf("ação: %s %s de %s", r.Method, r.URL.Path, r.RemoteAddr)
			}
			next(w, r)
		})
	}

	open("GET /api/status", func(*http.Request) (any, error) {
		return map[string]any{"configured": s.auth.configured(), "version": version}, nil
	})
	open("POST /api/setup", s.auth.setup)
	open("POST /api/login", s.auth.login)
	priv("POST /api/logout", s.auth.logout)
	priv("POST /api/password", s.auth.changePassword)

	priv("GET /api/system", func(*http.Request) (any, error) { return s.system.snapshot(), nil })
	priv("GET /api/jobs/{id}", s.jobs.get)
	priv("GET /api/ports/free", freePort)

	priv("GET /api/docker/info", s.docker.info)
	priv("GET /api/docker/containers", s.docker.containers)
	priv("GET /api/docker/stats", s.docker.stats)
	priv("GET /api/docker/containers/{id}/logs", s.docker.logs)
	priv("POST /api/docker/containers/{id}/{action}", s.docker.containerAction)
	priv("DELETE /api/docker/containers/{id}", s.docker.removeContainer)
	priv("GET /api/docker/images", s.docker.images)
	priv("DELETE /api/docker/images", s.docker.removeImage)
	priv("POST /api/docker/images/prune", s.docker.pruneImages)
	priv("POST /api/docker/images/pull", s.pullImage)
	priv("GET /api/docker/volumes", s.docker.volumes)
	priv("DELETE /api/docker/volumes/{name}", s.docker.removeVolume)

	priv("GET /api/catalog", s.catalog.get)
	priv("POST /api/catalog/refresh", s.catalog.update)
	priv("GET /api/apps", s.apps.list)
	priv("POST /api/apps", s.apps.install)
	priv("GET /api/apps/{name}", s.apps.get)
	priv("PUT /api/apps/{name}", s.apps.edit)
	priv("DELETE /api/apps/{name}", s.apps.remove)
	priv("POST /api/apps/{name}/{action}", s.apps.action)

	priv("GET /api/storage", s.storage.list)
	priv("GET /api/storage/{disk}/smart", s.storage.smart)
	priv("POST /api/storage/mount", s.storage.mount)
	priv("POST /api/storage/unmount", s.storage.unmount)
	priv("POST /api/storage/automount", s.storage.automount)
	priv("POST /api/storage/format", s.storage.format)
	priv("POST /api/storage/eject", s.storage.eject)

	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 404, map[string]string{"error": "rota não encontrada"})
	})
	sub, _ := fs.Sub(webFS, "web")
	mux.Handle("/", http.FileServerFS(sub))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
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
