package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestUSBPath(t *testing.T) {
	const host = "/sys/devices/pci0000:00/0000:00:14.0/"
	for _, c := range []struct{ sys, port, dev string }{
		// Uma baia com um circuito só: cada HD é um LUN do mesmo aparelho.
		{host + "usb2/2-1/2-1:1.0/host6/target6:0:0/6:0:0:0/block/sdb", host + "usb2/2-1", host + "usb2/2-1"},
		{host + "usb2/2-1/2-1:1.0/host6/target6:0:0/6:0:0:4/block/sdf", host + "usb2/2-1", host + "usb2/2-1"},
		// Uma baia que é um hub: cada HD é um aparelho.
		{host + "usb2/2-1/2-1.3/2-1.3:1.0/host7/target7:0:0/7:0:0:0/block/sdc", host + "usb2/2-1", host + "usb2/2-1/2-1.3"},
		{host + "ata1/host0/target0:0:0/0:0:0:0/block/sda", "", ""},
	} {
		port, dev := usbPath(c.sys)
		if port != c.port || dev != c.dev {
			t.Errorf("%s: porta %q, aparelho %q", c.sys, port, dev)
		}
	}
}

func TestDeadMounts(t *testing.T) {
	const info = `22 1 8:1 / / rw - ext4 /dev/sda1 rw
30 22 8:17 / /mnt/hd1 rw - ext4 /dev/sdb1 rw
31 30 8:33 / /mnt/hd1/dentro rw - ext4 /dev/sdc1 rw
32 22 8:49 / /mnt/meu\040hd rw - ext4 /dev/sdd1 rw
33 22 0:50 / /mnt/bt rw - btrfs /dev/sde1 rw
34 22 0:51 / /mnt/rede rw - cifs //pc/pasta rw
35 22 8:65 / /var/dados rw - ext4 /dev/sdf1 rw
36 22 0:52 / /mnt/lv rw - btrfs /dev/mapper/vg-lv rw
`
	alive := map[string]bool{"/sys/dev/block/8:1": true, "/sys/dev/block/8:49": true}
	got := deadMounts(info, func(p string) bool { return alive[p] })
	if want := []string{"/mnt/bt", "/mnt/hd1/dentro", "/mnt/hd1"}; !slices.Equal(got, want) {
		t.Errorf("%q, esperado %q", got, want)
	}
}

func TestAwayFrom(t *testing.T) {
	ours := []fstabLine{{"u1", "/mnt/hd1", true}, {"u2", "/mnt/hd2", false}}
	mounts := [][2]string{{"/", "/dev/sda1"}, {"/mnt/hd1", "/dev/sdb1"}}
	for p, want := range map[string]string{"/mnt/hd1/fotos": "", "/mnt/hd2": "/mnt/hd2", "/mnt/hd2/fotos": "/mnt/hd2", "/mnt/hd20": "", "/home/a": ""} {
		if got := awayFrom(p, ours, mounts); got != want {
			t.Errorf("%s: %q, esperado %q", p, got, want)
		}
	}
}

func TestFolderOfAnotherDisk(t *testing.T) {
	tab := filepath.Join(t.TempDir(), "fstab")
	if err := os.WriteFile(tab, []byte(fstabAdd("", "u1", "/mnt/painel-teste-hd1", "ext4")), 0o644); err != nil {
		t.Fatal(err)
	}
	s := &storage{fstab: tab}
	u1, u2 := "u1", "u2"
	if s.dirFree("/mnt/painel-teste-hd1", "u2") == nil || s.dirFree("/mnt/painel-teste-hd1", "u1") != nil || s.dirFree("/mnt/painel-teste-hd2", "u2") != nil {
		t.Error("a pasta de um disco desligado precisa ficar reservada só para ele")
	}
	if s.newDir("/mnt/painel-teste-hd1", &blk{Name: "x", UUID: &u2}) == nil || s.newDir("/mnt/painel-teste-hd1", &blk{Name: "x", UUID: &u1}) != nil {
		t.Error("formatar só pode reaproveitar a pasta do próprio disco")
	}
	if !twins([]*blk{{UUID: &u1}, {Children: []*blk{{UUID: &u1}}}}, "u1") || twins([]*blk{{UUID: &u1}, {UUID: &u2}}, "u1") {
		t.Error("cópias não reconhecidas")
	}
}

func TestReleasedSurvivesRestart(t *testing.T) {
	file := filepath.Join(t.TempDir(), "discos.json")
	u := "u1"
	d := &blk{Name: "nao-existe", UUID: &u}
	(&storage{state: file}).let(d, d)
	st := (&storage{state: file}).loadState()
	if !st.Released["u1"] || len(st.Settled) != 1 {
		t.Errorf("estado perdido: %+v", st)
	}
	os.WriteFile(file, []byte(`{"boot":"outro","settled":{"x":true},"released":{"u1":true}}`), 0o600)
	if st = (&storage{state: file}).loadState(); len(st.Settled) != 0 || !st.Released["u1"] {
		t.Errorf("depois de religar o servidor: %+v", st)
	}
}

// Na baia, o lsblk mostra o mesmo número para todos os HDs.
func TestHealthOfTwinsInBay(t *testing.T) {
	a := newAlerts(t.TempDir(), func() string { return "casa" })
	a.st.Config.Telegram = &telegramConf{Token: "t", Chat: 1}
	bay, model := "BAIA0001", "USB3 5BAY"
	for range 2 {
		for i, v := range []smartView{{Supported: true, Passed: true, Realloc: 8, Serial: "HD-A"}, {Supported: true, Passed: true, Serial: "HD-B"}} {
			d := &blk{Name: "sd" + string(rune('b'+i)), Serial: &bay, Model: &model}
			key, old := healthKey(d, v)
			f := judgeHealth(key, diskName(d), v)
			f.forget = append(f.forget, old)
			a.report(alertHealth, f)
		}
	}
	if len(a.st.Queue) != 1 || !a.isActive("health:HD-A") {
		t.Errorf("esperado um aviso só, do HD-A: %+v", a.st.Queue)
	}
}

func TestGoneIsOneAlert(t *testing.T) {
	a := newAlerts(t.TempDir(), func() string { return "casa" })
	a.st.Config.Telegram = &telegramConf{Token: "t", Chat: 1}
	gone := []absentDisk{{Dir: "/mnt/hd1"}, {Dir: "/mnt/hd2"}}
	for range 3 {
		a.report(alertHealth, judgeGone(gone, []string{"jellyfin"}))
	}
	if len(a.st.Queue) != 1 || !strings.Contains(a.st.Queue[0].Text, "/mnt/hd1, /mnt/hd2") || !strings.Contains(a.st.Queue[0].Text, "jellyfin") {
		t.Fatalf("aviso da baia desligada: %+v", a.st.Queue)
	}
	a.report(alertHealth, judgeGone(gone[:1], nil))
	a.report(alertHealth, judgeGone(nil, nil))
	if len(a.st.Queue) != 2 || a.st.Queue[1].Title != "Resolvido" {
		t.Errorf("aviso da volta: %+v", a.st.Queue)
	}
}
