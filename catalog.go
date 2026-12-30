package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"regexp"
	"slices"
	"sync"
	"time"
)

// A lista que vem dentro do programa. É a mesma que o painel busca no GitHub,
// e serve de reserva quando não há internet.
//
//go:embed catalog.json
var catalogJSON []byte

const (
	defaultCatalogURL = "https://raw.githubusercontent.com/vicentejreng-creator/painellinux/main/catalog.json"
	maxCatalog        = 4 << 20
	catalogEvery      = time.Hour
	// catalogFormat aumenta quando a lista passa a usar algo que painéis
	// antigos não entendem. Eles ignoram só os aplicativos com número maior.
	catalogFormat = 1
)

type catalogField struct {
	Key      string      `json:"key"`
	Label    string      `json:"label"`
	Hint     string      `json:"hint,omitempty"`
	Type     string      `json:"type,omitempty"` // text (padrão) ou password
	Value    string      `json:"value,omitempty"`
	Options  [][2]string `json:"options,omitempty"`
	Optional bool        `json:"optional,omitempty"`
}

type catalogApp struct {
	ID       string         `json:"id"`
	Title    string         `json:"title"`
	Category string         `json:"category"`
	Icon     string         `json:"icon"`
	Color    string         `json:"color"`
	Port     int            `json:"port"` // 0 quando o aplicativo não tem tela web
	Path     string         `json:"path,omitempty"`
	Desc     string         `json:"desc"`
	YAML     string         `json:"yaml"`
	Note     string         `json:"note"`
	Media    bool           `json:"media"`
	Arch     []string       `json:"arch"`
	Fields   []catalogField `json:"fields,omitempty"`
	Format   int            `json:"format,omitempty"`
}

var (
	rePlaceholder = regexp.MustCompile(`{{(\w+)}}`)
	reFieldKey    = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
	reAppPath     = regexp.MustCompile(`^(/[A-Za-z0-9._-]+)*/?$`)
	builtinFields = []string{"PORT", "DATA", "MEDIA", "SECRET", "TZ"}
)

func (a *catalogApp) check() error {
	switch {
	case !reApp.MatchString(a.ID):
		return errors.New("id inválido")
	case a.Title == "" || a.Category == "" || a.YAML == "" || len(a.Arch) == 0:
		return errors.New("falta title, category, yaml ou arch")
	case a.Port < 0 || a.Port > 65535:
		return errors.New("porta inválida")
	case !reAppPath.MatchString(a.Path):
		return errors.New("path inválido")
	}
	known := slices.Clone(builtinFields)
	for _, f := range a.Fields {
		if !reFieldKey.MatchString(f.Key) || slices.Contains(known, f.Key) || f.Label == "" {
			return fmt.Errorf("campo %q inválido ou repetido", f.Key)
		}
		known = append(known, f.Key)
	}
	for _, m := range rePlaceholder.FindAllStringSubmatch(a.YAML, -1) {
		if !slices.Contains(known, m[1]) {
			return fmt.Errorf("o yaml usa o campo desconhecido %s", m[1])
		}
	}
	return nil
}

// parseCatalog lê a lista e descarta só os aplicativos com problema, para que
// um erro de digitação em um deles não esvazie a loja.
func parseCatalog(b []byte) ([]catalogApp, []error, error) {
	var raw []json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, nil, fmt.Errorf("a lista não é um JSON válido: %w", err)
	}
	out, seen, skipped := []catalogApp{}, map[string]bool{}, []error{}
	for i, r := range raw {
		var head struct {
			ID     string
			Format int
		}
		_ = json.Unmarshal(r, &head)
		if head.Format > catalogFormat {
			skipped = append(skipped, fmt.Errorf("%s precisa de uma versão mais nova do painel", head.ID))
			continue
		}
		var a catalogApp
		err := json.Unmarshal(r, &a)
		if err == nil {
			err = a.check()
		}
		if err == nil && seen[a.ID] {
			err = errors.New("id repetido")
		}
		if err != nil {
			skipped = append(skipped, fmt.Errorf("item %d (%s): %w", i+1, head.ID, err))
			continue
		}
		seen[a.ID] = true
		out = append(out, a)
	}
	if len(out) == 0 {
		return nil, skipped, errors.New("a lista não tem nenhum aplicativo válido")
	}
	return out, skipped, nil
}

// catalog é a lista da loja: busca no GitHub e guarda uma cópia em disco.
type catalog struct {
	url    string // vazio desliga a busca
	file   string
	client *http.Client

	fetching sync.Mutex // uma busca por vez
	mu       sync.Mutex
	apps     []catalogApp
	etag     string
	updated  time.Time // última vez que a lista foi confirmada no GitHub
	tried    time.Time
	err      string
}

// catalogCache é a cópia em disco. Version e URL evitam que, depois de
// atualizar o painel ou trocar o endereço, uma cópia velha esconda a lista nova.
type catalogCache struct {
	Version string
	URL     string
	ETag    string
	Updated time.Time
	Apps    json.RawMessage
}

func newCatalog(file, url string) *catalog {
	if url == "off" {
		url = ""
	}
	c := &catalog{url: url, file: file, client: &http.Client{
		Timeout: 20 * time.Second,
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) > 5 || via[0].URL.Scheme == "https" && r.URL.Scheme != "https" {
				return errors.New("redirecionamento recusado")
			}
			return nil
		},
	}}
	apps, _, err := parseCatalog(catalogJSON)
	if err != nil {
		log.Printf("loja: lista interna: %v", err)
	}
	c.apps = apps
	var k catalogCache
	if b, err := os.ReadFile(file); err == nil && url != "" && json.Unmarshal(b, &k) == nil && k.Version == version && k.URL == url {
		if apps, _, err := parseCatalog(k.Apps); err == nil {
			c.apps, c.etag, c.updated = apps, k.ETag, k.Updated
		}
	}
	return c
}

// refresh busca a lista. Em caso de erro, a que já estava em uso continua.
func (c *catalog) refresh(ctx context.Context) error {
	c.fetching.Lock()
	defer c.fetching.Unlock()
	err := c.fetch(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tried, c.err = time.Now(), ""
	if err != nil {
		c.err = err.Error()
		log.Printf("loja: não consegui atualizar a lista: %v", err)
	}
	return err
}

func (c *catalog) fetch(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "painel-linux")
	c.mu.Lock()
	etag := c.etag
	c.mu.Unlock()
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	res, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	now := time.Now()
	if res.StatusCode == http.StatusNotModified && etag != "" {
		c.mu.Lock()
		c.updated = now
		c.mu.Unlock()
		return nil
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("o endereço da lista respondeu %s", res.Status)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, maxCatalog+1))
	if err != nil {
		return err
	}
	if len(b) > maxCatalog {
		return errors.New("a lista é grande demais")
	}
	apps, skipped, err := parseCatalog(b)
	if err != nil {
		return err
	}
	for _, s := range skipped {
		log.Printf("loja: aplicativo ignorado: %v", s)
	}
	etag = res.Header.Get("ETag")
	c.mu.Lock()
	c.apps, c.etag, c.updated = apps, etag, now
	c.mu.Unlock()
	k, err := json.Marshal(catalogCache{version, c.url, etag, now, b})
	if err == nil {
		err = writeAtomic(c.file, k, 0o600)
	}
	if err != nil {
		log.Printf("loja: não consegui guardar a cópia da lista: %v", err)
	}
	return nil
}

func (c *catalog) state() map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := map[string]any{"apps": c.apps, "remote": c.url != "", "error": c.err}
	if !c.updated.IsZero() {
		out["updated"] = c.updated
	}
	return out
}

// get devolve a lista. Se a última busca tem mais de uma hora, tenta outra e
// espera só um pouco: sem internet, a loja abre com a cópia que tem.
func (c *catalog) get(*http.Request) (any, error) {
	c.mu.Lock()
	stale := c.url != "" && time.Since(c.tried) > catalogEvery
	if stale {
		c.tried = time.Now()
	}
	c.mu.Unlock()
	if stale {
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = c.refresh(context.Background())
		}()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	}
	return c.state(), nil
}

// update é o botão "Atualizar lista".
func (c *catalog) update(r *http.Request) (any, error) {
	if c.url == "" {
		return nil, bad("a busca da lista está desligada (PAINEL_CATALOG_URL=off)")
	}
	if err := c.refresh(r.Context()); err != nil {
		return nil, &httpError{502, "não consegui buscar a lista: " + err.Error()}
	}
	return c.state(), nil
}
