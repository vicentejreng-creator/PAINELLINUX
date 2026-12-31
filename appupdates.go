package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// appUpdates diz quais aplicativos instalados têm versão nova. Ele só pergunta ao
// registro o código (digest) da imagem e compara com o da que está em uso: nada é
// baixado, e a consulta não conta no limite de downloads do Docker Hub.
type appUpdates struct {
	apps   *apps
	client *http.Client
	scheme string // https; os testes usam http

	checking sync.Mutex
	mu       sync.Mutex
	found    map[string]appUpdate
	checked  time.Time
}

type appUpdate struct {
	Available bool     `json:"available"`
	Images    []string `json:"images"`            // imagens com versão nova
	Unknown   []string `json:"unknown,omitempty"` // imagens que não deu para conferir
}

func newAppUpdates(a *apps) *appUpdates {
	return &appUpdates{apps: a, client: webClient(20 * time.Second), scheme: "https", found: map[string]appUpdate{}}
}

type imageRef struct{ host, repo, tag string }

var errPinned = errors.New("imagem fixada")

// parseRef separa "nginx:alpine" em registro, repositório e versão.
func parseRef(s string) (r imageRef, err error) {
	if strings.Contains(s, "@") {
		return r, errPinned // presa a um código exato: nunca muda
	}
	r.host, r.repo, r.tag = "registry-1.docker.io", s, "latest"
	if i := strings.LastIndex(s, ":"); i > strings.LastIndex(s, "/") {
		r.repo, r.tag = s[:i], s[i+1:]
	}
	if h, rest, ok := strings.Cut(r.repo, "/"); ok && (strings.ContainsAny(h, ".:") || h == "localhost") {
		r.repo = rest
		if h != "docker.io" && h != "index.docker.io" {
			r.host = h
		}
	}
	if r.host == "registry-1.docker.io" && !strings.Contains(r.repo, "/") {
		r.repo = "library/" + r.repo
	}
	if !reImage.MatchString(r.host+"/"+r.repo+":"+r.tag) || strings.Contains(r.repo, "..") {
		return r, errors.New("nome de imagem inválido")
	}
	return r, nil
}

var reChallenge = regexp.MustCompile(`(\w+)="([^"]*)"`)

// token pede o acesso anônimo que os registros públicos exigem.
func (a *appUpdates) token(ctx context.Context, challenge string) (string, error) {
	kind, rest, _ := strings.Cut(challenge, " ")
	p := map[string]string{}
	for _, m := range reChallenge.FindAllStringSubmatch(rest, -1) {
		p[m[1]] = m[2]
	}
	realm, err := url.Parse(p["realm"])
	if !strings.EqualFold(kind, "bearer") || err != nil || realm.Scheme != a.scheme {
		return "", errors.New("o registro exige senha")
	}
	q := realm.Query()
	for _, k := range []string{"service", "scope"} {
		if p[k] != "" {
			q.Set(k, p[k])
		}
	}
	realm.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, realm.String(), nil)
	if err != nil {
		return "", err
	}
	res, err := a.client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	var v struct {
		Token  string
		Access string `json:"access_token"`
	}
	_ = json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&v)
	if v.Token == "" {
		v.Token = v.Access
	}
	if res.StatusCode != http.StatusOK || v.Token == "" {
		return "", fmt.Errorf("o registro recusou o acesso (%s)", res.Status)
	}
	return v.Token, nil
}

// remote devolve o código da imagem publicada agora.
func (a *appUpdates) remote(ctx context.Context, r imageRef) (string, error) {
	token := ""
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodHead, a.scheme+"://"+r.host+"/v2/"+r.repo+"/manifests/"+r.tag, nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("User-Agent", "painel-linux")
		req.Header.Set("Accept", "application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res, err := a.client.Do(req)
		if err != nil {
			return "", err
		}
		res.Body.Close()
		if res.StatusCode == http.StatusUnauthorized && token == "" {
			if token, err = a.token(ctx, res.Header.Get("WWW-Authenticate")); err != nil {
				return "", err
			}
			continue
		}
		d := res.Header.Get("Docker-Content-Digest")
		if res.StatusCode != http.StatusOK || !strings.HasPrefix(d, "sha256:") {
			return "", fmt.Errorf("o registro respondeu %s", res.Status)
		}
		return d, nil
	}
}

// inUse lista, por imagem do docker-compose, os códigos da que o container usa.
func (a *appUpdates) inUse(name string, cs []container) (map[string][][]string, error) {
	b, err := exec.Command("docker", "compose", "-p", name, "-f", a.apps.path(name, "docker-compose.yml"), "config", "--format", "json").Output()
	if err != nil {
		return nil, fmt.Errorf("não consegui ler o docker-compose de %s", name)
	}
	var cfg struct {
		Services map[string]struct{ Image string }
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return nil, err
	}
	out := map[string][][]string{}
	for _, c := range cs {
		img := cfg.Services[c.Labels["com.docker.compose.service"]].Image
		if c.Labels["com.docker.compose.project"] != name || img == "" {
			continue
		}
		var i struct{ RepoDigests []string }
		if err := a.apps.docker.call("GET", "/images/"+c.ImageID+"/json", nil, &i); err != nil {
			return nil, err
		}
		ds := []string{}
		for _, d := range i.RepoDigests {
			_, sum, _ := strings.Cut(d, "@")
			ds = append(ds, sum)
		}
		if len(ds) > 0 { // sem código, a imagem foi feita neste servidor
			out[img] = append(out[img], ds)
		}
	}
	return out, nil
}

// checkApp confere um aplicativo. O erro só vem quando nem deu para olhar.
func (a *appUpdates) checkApp(ctx context.Context, name string, cs []container) (appUpdate, error) {
	u := appUpdate{Images: []string{}}
	used, err := a.inUse(name, cs)
	if err != nil {
		return u, err
	}
	for img, all := range used {
		ref, err := parseRef(img)
		if errors.Is(err, errPinned) {
			continue
		}
		now := ""
		if err == nil {
			now, err = a.remote(ctx, ref)
		}
		if err != nil {
			log.Printf("atualização: %s (%s): %v", name, img, err)
			u.Unknown = append(u.Unknown, img)
			continue
		}
		if slices.ContainsFunc(all, func(ds []string) bool { return !slices.Contains(ds, now) }) {
			u.Images = append(u.Images, img)
		}
	}
	slices.Sort(u.Images)
	slices.Sort(u.Unknown)
	u.Available = len(u.Images) > 0
	return u, nil
}

// refresh confere todos os aplicativos.
func (a *appUpdates) refresh() error {
	a.checking.Lock()
	defer a.checking.Unlock()
	names, err := a.apps.names()
	if err != nil || len(names) == 0 {
		return err
	}
	cs, err := a.apps.docker.ps(true)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	out := map[string]appUpdate{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	unknown := false
	for _, n := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			u, err := a.checkApp(ctx, n, cs)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				log.Printf("atualização: %v", err)
				unknown = true
				return
			}
			unknown = unknown || len(u.Unknown) > 0
			out[n] = u
		}()
	}
	wg.Wait()
	a.mu.Lock()
	// Uma falha de rede não apaga um aviso que já se sabia verdadeiro.
	for n, u := range out {
		if old := a.found[n]; old.Available && !u.Available && len(u.Unknown) > 0 {
			old.Unknown = u.Unknown
			out[n] = old
		}
	}
	a.found, a.checked = out, time.Now() // mapa novo: o anterior pode estar sendo lido
	a.mu.Unlock()
	if unknown {
		return errors.New("nem todas as imagens puderam ser conferidas")
	}
	return nil
}

// again confere de novo um aplicativo que acabou de mudar.
func (a *appUpdates) again(name string) {
	a.mu.Lock()
	delete(a.found, name)
	a.mu.Unlock()
	go a.recheck(name)
}

func (a *appUpdates) recheck(name string) {
	a.checking.Lock()
	defer a.checking.Unlock()
	if !a.apps.exists(name) {
		return
	}
	cs, err := a.apps.docker.ps(true)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if u, err := a.checkApp(ctx, name, cs); err == nil {
		a.mu.Lock()
		a.found[name] = u
		a.mu.Unlock()
	}
}

func (a *appUpdates) state(*http.Request) (any, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := map[string]any{"apps": maps.Clone(a.found)}
	if !a.checked.IsZero() {
		out["checked"] = a.checked
	}
	return out, nil
}

func (a *appUpdates) check(r *http.Request) (any, error) {
	var he *httpError
	if err := a.refresh(); errors.As(err, &he) {
		return nil, err
	}
	return a.state(r)
}
