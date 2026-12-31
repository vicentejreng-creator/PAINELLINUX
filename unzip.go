package main

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

func (f *files) unzip(r *http.Request) (any, error) {
	var in fileReq
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	u, err := f.actor(r)
	if err != nil {
		return nil, err
	}
	q := fileReq{Op: "unzip", Path: needPath(in.Path)}
	f.record(r, "extrair", q.Path)
	return f.jobs.start("Extrair ZIP", func(j *job) error {
		_, _, err := f.call(context.Background(), u, q, nil, j)
		return err
	}), nil
}

// cp850 é a tabela que o Windows em português usa nos nomes de ZIPs antigos.
var cp850 = []rune("ÇüéâäàåçêëèïîìÄÅÉæÆôöòûùÿÖÜø£Ø×ƒáíóúñÑªº¿®¬½¼¡«»░▒▓│┤ÁÂÀ©╣║╗╝¢¥┐└┴┬├─┼ãÃ╚╔╩╦╠═╬¤ðÐÊËÈıÍÎÏ┘┌█▄¦Ì▀ÓßÔÒõÕµþÞÚÛÙýÝ¯´\u00ad±‗¾¶§÷¸°¨·¹³²■\u00a0")

func zipName(f *zip.File) string {
	n := f.Name
	if f.Flags&0x800 == 0 && !utf8.ValidString(n) {
		var b strings.Builder
		for i := range len(n) {
			if n[i] < 0x80 {
				b.WriteByte(n[i])
			} else {
				b.WriteRune(cp850[n[i]-0x80])
			}
		}
		n = b.String()
	}
	if f.CreatorVersion>>8 != 3 { // fora do Unix, alguns programas gravam a barra do Windows
		n = strings.ReplaceAll(n, `\`, "/")
	}
	return n
}

// unzipFile extrai para uma pasta temporária ao lado do ZIP e só no fim dá o nome
// certo: nada que já existe é alterado, e uma falha não deixa restos.
func unzipFile(src string, out io.Writer) (err error) {
	file, st, err := openRegular(src)
	if err != nil {
		return err
	}
	defer file.Close()
	z, err := zip.NewReader(file, st.Size())
	if err != nil {
		return bad("este arquivo não é um ZIP válido ou está incompleto")
	}
	z.RegisterDecompressor(9, newInflate64)
	dir := filepath.Dir(src)
	c := &copier{out: out, last: time.Now()}
	var need uint64
	for _, f := range z.File {
		name := zipName(f)
		if f.Flags&1 != 0 {
			return bad("este ZIP tem senha, e o painel ainda não extrai arquivos com senha")
		}
		if !filepath.IsLocal(name) || strings.ContainsRune(name, 0) {
			return bad("este ZIP tenta gravar fora da pasta (%s) e não foi extraído", name)
		}
		if f.Method != zip.Store && f.Method != zip.Deflate && f.Method != 9 {
			return bad("este ZIP usa um tipo de compressão que o painel não conhece (%d)", f.Method)
		}
		if need += f.UncompressedSize64; need < f.UncompressedSize64 || need > 1<<62 {
			return bad("este ZIP informa um tamanho impossível")
		}
	}
	if len(z.File) == 0 {
		return bad("este ZIP está vazio")
	}
	if _, _, free := usage(dir); need > free {
		return &httpError{507, fmt.Sprintf("não há espaço livre no disco: o conteúdo ocupa %d MB e há %d MB livres", need/1e6, free/1e6)}
	}
	c.total = int64(need)
	tmp, err := os.MkdirTemp(dir, ".painel-extrair-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	skipped := 0
	dates := map[string]time.Time{}
	for _, f := range z.File {
		name := zipName(f)
		p := filepath.Join(tmp, filepath.FromSlash(name))
		if f.Mode().IsDir() || strings.HasSuffix(name, "/") {
			if err := os.MkdirAll(p, 0o777); err != nil {
				return zipError(name, err)
			}
			dates[p] = f.Modified
			continue
		}
		if !f.Mode().IsRegular() { // um atalho poderia apontar para fora da pasta
			skipped++
			fmt.Fprintf(out, "Pulado, é um atalho ou arquivo especial: %s\n", name)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o777); err != nil {
			return zipError(name, err)
		}
		if err := unzipOne(f, p, c); err != nil {
			return zipError(name, err)
		}
	}
	for p, t := range dates { // só agora, porque gravar dentro muda a data da pasta
		if !t.IsZero() {
			_ = os.Chtimes(p, time.Time{}, t)
		}
	}

	// Se tudo já está dentro de uma única pasta, ela não precisa de outra em volta.
	from, name := tmp, strings.TrimSuffix(filepath.Base(src), filepath.Ext(src))
	top, err := os.ReadDir(tmp)
	if err != nil {
		return err
	}
	if len(top) == 0 {
		return bad("este ZIP só tem atalhos, que o painel não extrai")
	}
	if len(top) == 1 {
		from, name = filepath.Join(tmp, top[0].Name()), top[0].Name()
	} else {
		_ = os.Chmod(tmp, 0o755)
	}
	dst := filepath.Join(dir, name)
	if _, err := os.Lstat(dst); err == nil {
		dst = freeName(dst)
	}
	if err := os.Rename(from, dst); err != nil {
		return err
	}
	fmt.Fprintf(out, "Extraído em: %s\n", dst)
	if skipped > 0 {
		fmt.Fprintf(out, "%d itens ficaram de fora.\n", skipped)
	}
	return nil
}

// zipError troca o caminho temporário, que não diz nada, pelo nome dentro do ZIP.
func zipError(name string, err error) error {
	if errors.Is(err, zip.ErrChecksum) || errors.Is(err, zip.ErrFormat) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, errInflate) {
		return bad("o ZIP está danificado em %s; nada foi extraído", name)
	}
	he := fileError(err)
	msg, _, _ := strings.Cut(he.msg, ": /")
	return &httpError{he.code, msg + " (" + name + ")"}
}

func unzipOne(f *zip.File, p string, c *copier) error {
	r, err := f.Open()
	if err != nil {
		return err
	}
	defer r.Close()
	mode := f.Mode().Perm()
	if mode == 0 {
		mode = 0o666
	}
	w, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, mode&fs.FileMode(0o777)|0o600)
	if err != nil {
		return err
	}
	// O limite segura um ZIP que mente o tamanho para encher o disco.
	limit := int64(f.UncompressedSize64)
	n, err := io.Copy(w, io.TeeReader(io.LimitReader(r, limit+1), c))
	if err == nil && n > limit {
		err = zip.ErrFormat
	}
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	if err == nil && !f.Modified.IsZero() {
		_ = os.Chtimes(p, time.Time{}, f.Modified)
	}
	return err
}
