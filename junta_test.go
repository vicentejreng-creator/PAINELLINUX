package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// O que foi excluído não entra no backup das pastas, mas nomes parecidos entram.
func TestBackupSkipsTrash(t *testing.T) {
	f := newFix(t)
	f.write("ana/a.txt", "fica")
	f.write("ana/.local/share/Trash/files/b.txt", "lixo")
	f.write(".Trash-1000/files/c.txt", "lixo")
	f.write(".Trash-de-ideias/d.txt", "fica")
	got := f.tree(f.backup())
	for p, want := range map[string]bool{"ana/a.txt": true, "ana/.local/share/Trash": false, ".Trash-1000": false, ".Trash-de-ideias/d.txt": true} {
		if _, ok := got[p]; ok != want {
			t.Errorf("%s na cópia: %v", p, ok)
		}
	}
	// Restaurar no lugar não traz nem apaga a lixeira de agora.
	if _, err := os.Stat(filepath.Join(f.src, ".Trash-1000/files/c.txt")); err != nil {
		t.Error(err)
	}
}

func TestSearchSkipsBackup(t *testing.T) {
	for p, want := range map[string]bool{"/mnt/hd/painel-backup": true, "/mnt/hd/.Trash-1000": true, "/home/ana/.local/share/Trash": true, "/mnt/hd/fotos": false} {
		if skipSearch(p) != want {
			t.Errorf("%s: esperava pular=%v", p, want)
		}
	}
}

// O caminho inteiro: um backup automático que falha chega à fila de avisos, e
// nenhum backup começa durante uma atualização.
func TestBackupTalksToOthers(t *testing.T) {
	a := newAlerts(t.TempDir(), func() string { return "servidor" })
	a.st.Config.On, a.st.Config.Telegram = true, &telegramConf{}
	b := newBackup(t.TempDir(), nil, nil, nil, newJobs())
	b.notify = a.notify
	fail := bkResult{Kind: "backup", Status: "error", Auto: true, Message: "o disco de backup não está conectado"}
	b.record(fail)
	n := len(a.st.Queue)
	if n == 0 {
		t.Fatal("a falha do backup não gerou aviso")
	}
	fail.Auto = false
	b.record(fail)
	if len(a.st.Queue) != n {
		t.Error("um backup feito na hora não deveria avisar")
	}
	b.conf.Enabled, b.updating = true, func() bool { return true }
	b.state.Slot = time.Time{}
	if _, err := b.runNow(nil); err != errUpdating {
		t.Errorf("começou durante uma atualização: %v", err)
	}
}
