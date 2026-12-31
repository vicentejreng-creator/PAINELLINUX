package main

import (
	"bufio"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
)

const maxFound = 1000

// search envia os resultados conforme aparecem, um JSON por linha. Fechar a tela
// interrompe a busca.
func (f *files) search(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query()
	q := fileReq{Op: "search", Path: p.Get("path"), Name: p.Get("q"), Hidden: p.Get("hidden") == "1"}
	out := &lineWriter{w: w}
	u, err := f.actor(r)
	if err == nil {
		q.Home = u.Home
		_, _, err = f.call(r.Context(), u, q, nil, out)
	}
	if err == nil || r.Context().Err() != nil {
		return
	}
	he := fileError(err)
	if !out.started {
		writeJSON(w, he.code, map[string]string{"error": he.msg})
		return
	}
	b, _ := json.Marshal(map[string]string{"error": he.msg})
	_, _ = out.Write(append(b, '\n'))
}

type lineWriter struct {
	w       http.ResponseWriter
	started bool
}

func (l *lineWriter) Write(b []byte) (int, error) {
	if !l.started {
		l.started = true
		l.w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
		l.w.Header().Set("Cache-Control", "no-store")
	}
	n, err := l.w.Write(b)
	_ = http.NewResponseController(l.w).Flush()
	return n, err
}

var foldTable = strings.NewReplacer("á", "a", "à", "a", "â", "a", "ã", "a", "ä", "a", "å", "a", "é", "e", "è", "e", "ê", "e", "ë", "e", "í", "i", "ì", "i", "î", "i", "ï", "i", "ó", "o", "ò", "o", "ô", "o", "õ", "o", "ö", "o", "ú", "u", "ù", "u", "û", "u", "ü", "u", "ç", "c", "ñ", "n", "ý", "y")

// fold tira acentos e maiúsculas. O Mac grava o acento como um caractere separado.
func fold(s string) string {
	s = strings.Map(func(r rune) rune {
		if r >= 0x300 && r <= 0x36f {
			return -1
		}
		return unicode.ToLower(r)
	}, s)
	return foldTable.Replace(s)
}

// matcher aceita várias palavras, em qualquer ordem, ou um modelo como *.pdf.
func matcher(text string) (func(string) bool, error) {
	text = fold(strings.TrimSpace(text))
	if text == "" || len(text) > 200 {
		return nil, bad("digite o que procurar")
	}
	if strings.ContainsAny(text, "*?") {
		if _, err := path.Match(text, ""); err != nil {
			return nil, bad("modelo de busca inválido")
		}
		return func(n string) bool { ok, _ := path.Match(text, fold(n)); return ok }, nil
	}
	words := strings.Fields(text)
	return func(n string) bool {
		n = fold(n)
		return !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(n, w) })
	}, nil
}

type foundEntry struct {
	fileEntry
	Path string `json:"path"`
}

type searchState struct {
	Seen   int  `json:"seen"`
	Denied int  `json:"denied"` // pastas que o usuário não pode abrir
	Done   bool `json:"done"`
	More   bool `json:"more"` // parou no limite de resultados
}

// skipSearch deixa de fora as pastas que não têm arquivos de verdade, as lixeiras e
// as cópias do backup, que repetiriam cada arquivo e não devem ser mexidas à mão.
func skipSearch(p string) bool {
	switch p {
	case "/proc", "/sys", "/dev", "/run", "/var/lib/docker", "/var/lib/containerd":
		return true
	}
	return slices.Contains(downMounts, p) || isTrash(p) || filepath.Base(p) == bkTop
}

// searchFiles roda com as credenciais do usuário: só aparece o que o Linux deixa
// ele ver. Sem pasta, procura em tudo, começando pelos lugares mais prováveis.
func searchFiles(q fileReq, out io.Writer) error {
	match, err := matcher(q.Name)
	if err != nil {
		return err
	}
	var roots []string
	if q.Path != "" {
		if _, err := os.ReadDir(q.Path); err != nil {
			return err
		}
		roots = []string{q.Path}
	} else {
		for _, p := range places(q.Home) {
			if p["path"] != "/" {
				roots = append(roots, p["path"])
			}
		}
		roots = append(roots, "/")
	}
	for i := range roots {
		if real, err := filepath.EvalSymlinks(roots[i]); err == nil {
			roots[i] = real
		}
	}
	w := bufio.NewWriterSize(out, 32<<10)
	enc := json.NewEncoder(w)
	names, st, last, found := newNames(), searchState{}, time.Now(), 0
	for i, root := range roots {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if time.Since(last) > 300*time.Millisecond {
				last = time.Now()
				if err := enc.Encode(st); err != nil {
					return err
				}
				if err := w.Flush(); err != nil {
					return err
				}
			}
			if err != nil {
				if d != nil && d.IsDir() {
					st.Denied++
				}
				return nil
			}
			if p == root {
				return nil
			}
			if d.Name()[0] == '.' && !q.Hidden {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if d.IsDir() && (skipSearch(p) || slices.Contains(roots[:i], p)) {
				return fs.SkipDir
			}
			st.Seen++
			if !match(d.Name()) {
				return nil
			}
			fi, err := d.Info()
			if err != nil {
				return nil
			}
			if found++; found > maxFound {
				st.More = true
				return fs.SkipAll
			}
			return enc.Encode(foundEntry{names.entry(p, fi), p})
		})
		if err != nil {
			return err
		}
		if st.More {
			break
		}
	}
	st.Done = true
	if err := enc.Encode(st); err != nil {
		return err
	}
	return w.Flush()
}
