package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestReadStart(t *testing.T) {
	dir := t.TempDir()
	for name, c := range map[string]struct {
		data []byte
		want contentState
	}{"zerado": {make([]byte, 128<<10), contentBlank}, "dados": {append(make([]byte, 510), 0x55, 0xaa), contentUnknown}, "sem-leitura": {nil, contentMute}} {
		p := filepath.Join(dir, name)
		os.WriteFile(p, c.data, 0o600)
		if got := readStart(p); got != c.want {
			t.Errorf("%s: %q, esperado %q", name, got, c.want)
		}
	}
	if readStart(filepath.Join(dir, "nao-existe")) != contentMute {
		t.Error("disco que não abre precisa contar como mudo")
	}
}

// Abrir um FIFO sem ninguém do outro lado trava, como um disco que não responde.
func TestHungDiskCannotBeFormatted(t *testing.T) {
	p := filepath.Join(t.TempDir(), "disco")
	if err := syscall.Mkfifo(p, 0o600); err != nil {
		t.Fatal(err)
	}
	s, d := &storage{}, &blk{Name: "travado", Path: p}
	if s.content(d) != contentChecking || s.formattable(d) == nil {
		t.Fatal("ainda não leu, então não pode formatar")
	}
	for _, x := range s.probes {
		x.start = time.Now().Add(-time.Minute)
	}
	if s.content(d) != contentMute || s.formattable(d) == nil {
		t.Error("disco travado precisa contar como mudo")
	}
	w, err := os.OpenFile(p, os.O_WRONLY, 0) // solta a leitura presa
	if err == nil {
		w.Close()
	}
}

func TestMuteAlertAndForeignMount(t *testing.T) {
	f := judgeMute([]string{"Disco sdb (1 TB)"}, []absentDisk{{Dir: "/mnt/usb1"}})
	if len(f.bad) != 1 || !strings.Contains(f.bad[0].Text, "Não formate") || !strings.Contains(f.bad[0].Text, "/mnt/usb1") {
		t.Errorf("aviso: %+v", f)
	}
	got := fstabData("UUID=r / ext4 defaults 0 1\nUUID=a /mnt/usb1 ntfs-3g nofail 0 0\nUUID=b /mnt/x ext4 noauto 0 0\n#UUID=c /mnt/y ext4 defaults 0 0\n//pc/p /mnt/rede cifs defaults 0 0\n")
	if len(got) != 1 || got[0] != (fstabLine{"a", "/mnt/usb1", false}) {
		t.Errorf("montagens: %+v", got)
	}
}
