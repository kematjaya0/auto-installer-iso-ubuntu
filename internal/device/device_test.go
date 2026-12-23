package device

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

type m = map[string]any

// node meniru satu entri lsblk; kv menimpa kolom bawaannya.
func node(path, typ string, kv m, children ...m) m {
	n := m{"path": path, "kname": filepath.Base(path), "pkname": nil, "size": 1000, "type": typ,
		"tran": nil, "rm": false, "ro": false, "model": nil, "serial": nil, "label": nil,
		"fstype": nil, "uuid": nil, "mountpoints": []any{nil}}
	for k, v := range kv {
		n[k] = v
	}
	if len(children) > 0 {
		n["children"] = children
	}
	return n
}

func usb(path string, children ...m) m {
	return node(path, "disk", m{"tran": "usb", "serial": "S-" + filepath.Base(path)}, children...)
}

func mounted(points ...any) m { return m{"mountpoints": points} }

func parse(t *testing.T, nodes ...m) []Device {
	t.Helper()
	b, err := json.Marshal(m{"blockdevices": nodes})
	if err != nil {
		t.Fatal(err)
	}
	devs, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	return devs
}

func paths(devs []Device) string {
	var p []string
	for _, d := range devs {
		p = append(p, d.Path)
	}
	return strings.Join(p, " ")
}

func TestParse(t *testing.T) {
	b, err := os.ReadFile("testdata/lsblk.json")
	if err != nil {
		t.Fatal(err)
	}
	got, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	want := []Device{{
		Path: "/dev/sdb", Model: "Cruzer Blade", Serial: "USB0001", Size: 30765219840,
		Labels:    []string{"UBUNTU 24_0"},
		Mounts:    []string{"/media/user/UBUNTU 24_0"},
		PartPaths: []string{"/dev/sdb1"},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v\nwant %#v", got, want)
	}
}

func TestEligibility(t *testing.T) {
	cases := []struct {
		name string
		node m
		ok   bool
	}{
		{"usb polos", usb("/dev/sdb"), true},
		{"dua huruf", usb("/dev/sdaa"), true},
		{"bukan disk", node("/dev/sdb", "part", m{"tran": "usb"}), false},
		{"type null", node("/dev/sdb", "disk", m{"tran": "usb", "type": nil}), false},
		{"sata", node("/dev/sdb", "disk", m{"tran": "sata"}), false},
		{"tran null", node("/dev/sdb", "disk", nil), false},
		{"ro", node("/dev/sdb", "disk", m{"tran": "usb", "ro": true}), false},
		{"ro lama 1", node("/dev/sdb", "disk", m{"tran": "usb", "ro": "1"}), false},
		{"ro lama 0", node("/dev/sdb", "disk", m{"tran": "usb", "ro": "0", "rm": "1"}), true},
		{"ro null", node("/dev/sdb", "disk", m{"tran": "usb", "ro": nil}), false},
		{"size string", node("/dev/sdb", "disk", m{"tran": "usb", "size": "1000"}), true},
		{"size nol", node("/dev/sdb", "disk", m{"tran": "usb", "size": "0"}), false},
		{"size null", node("/dev/sdb", "disk", m{"tran": "usb", "size": nil}), false},
		{"nvme", usb("/dev/nvme0n1"), false},
		{"mmc", usb("/dev/mmcblk0"), false},
		{"path partisi", usb("/dev/sdb1"), false},
		{"path by-id", usb("/dev/disk/by-id/sdb"), false},
		{"path baris baru", usb("/dev/sdb\n"), false},
	}
	for _, c := range cases {
		if got := len(parse(t, c.node)) == 1; got != c.ok {
			t.Errorf("%s: lolos=%v, want %v", c.name, got, c.ok)
		}
	}
}

func TestAllowedMounts(t *testing.T) {
	allowed := []string{"/media/u/x", "/run/media/u/L", "/mnt", "/mnt/", "/mnt/usb"}
	denied := []string{"/", "/boot/efi", "/home", "/data", "/homework", "/mediax/a", "/media", "/media/",
		"/media/../data", "/run/media", "/mntx", "/cdrom", "[SWAP]", "media/u/x", "."}
	for _, mp := range append(denied, allowed...) {
		ok := slices.Contains(allowed, mp)
		part := node("/dev/sdb1", "part", mounted("/media/u/y", mp))
		if got := len(parse(t, usb("/dev/sdb", part))) == 1; got != ok {
			t.Errorf("partisi %s: lolos=%v, want %v", mp, got, ok)
		}
		disk := usb("/dev/sdb")
		disk["mountpoints"] = []any{mp}
		if got := len(parse(t, disk)) == 1; got != ok {
			t.Errorf("disk %s: lolos=%v, want %v", mp, got, ok)
		}
		old := node("/dev/sdb1", "part", m{"mountpoint": mp})
		delete(old, "mountpoints")
		if got := len(parse(t, usb("/dev/sdb", old))) == 1; got != ok {
			t.Errorf("mountpoint lama %s: lolos=%v, want %v", mp, got, ok)
		}
	}
	if got := paths(parse(t, usb("/dev/sdb", node("/dev/sdb1", "part", nil)))); got != "/dev/sdb" {
		t.Errorf("tanpa mount: %q", got)
	}
	split := usb("/dev/sdb",
		node("/dev/sdb1", "part", mounted("/media/u/a")),
		node("/dev/sdb2", "part", mounted("/data")))
	if got := paths(parse(t, split)); got != "" {
		t.Errorf("satu partisi di /data: %q", got)
	}
}

// Mount tak lazim pada disk lain tidak boleh menyembunyikan USB biasa.
func TestUnrelatedMounts(t *testing.T) {
	ssd := node("/dev/sda", "disk", m{"tran": "sata"},
		node("/dev/sda1", "part", mounted("/data")),
		node("/dev/sda2", "part", mounted("[SWAP]")),
		node("/dev/sda3", "part", m{"fstype": "btrfs", "uuid": "U1", "mountpoints": []any{"/srv/x"}}))
	nodes := []m{ssd,
		node("/dev/loop0", "loop", mounted("/snap/core/1")),
		node("/dev/zram0", "disk", mounted("[SWAP]")),
		usb("/dev/sdb", node("/dev/sdb1", "part", m{"fstype": "btrfs", "uuid": "U2", "mountpoints": []any{"/media/u/a"}})),
	}
	for name, in := range map[string][]m{"bersarang": nodes, "datar": flatten(nil, nodes, true)} {
		if got := paths(parse(t, in...)); got != "/dev/sdb" {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// flatten mengubah pohon menjadi keluaran datar dengan pkname terisi.
func flatten(pkname any, nodes []m, withPK bool) []m {
	var out []m
	for _, n := range nodes {
		c := m{}
		for k, v := range n {
			if k != "children" {
				c[k] = v
			}
		}
		c["pkname"] = pkname
		if !withPK {
			delete(c, "pkname")
			delete(c, "kname")
		}
		out = append(out, c)
		if ch, ok := n["children"].([]m); ok {
			out = append(out, flatten(n["kname"], ch, withPK)...)
		}
	}
	return out
}

// Root di dalam LUKS lalu LVM di atas USB; USB lain tetap tampil.
func luksLVM() []m {
	lv := node("/dev/mapper/vg-root", "lvm", m{"kname": "dm-1", "mountpoints": []any{"/"}})
	crypt := node("/dev/mapper/luks-x", "crypt", m{"kname": "dm-0", "fstype": "LVM2_member"}, lv)
	return []m{
		usb("/dev/sdb", node("/dev/sdb1", "part", m{"fstype": "crypto_LUKS"}, crypt)),
		usb("/dev/sdc", node("/dev/sdc1", "part", mounted("/media/u/data"))),
	}
}

// RAID atas dua USB; md0 muncul di bawah keduanya.
func raid(mount string) []m {
	md := func() m { return node("/dev/md0", "raid1", mounted(mount)) }
	return []m{
		usb("/dev/sdb", node("/dev/sdb1", "part", m{"fstype": "linux_raid_member"}, md())),
		usb("/dev/sdc", node("/dev/sdc1", "part", m{"fstype": "linux_raid_member"}, md())),
		usb("/dev/sdd"),
	}
}

func TestStacked(t *testing.T) {
	for name, c := range map[string]struct {
		nodes []m
		want  string
	}{
		"luks+lvm":    {luksLVM(), "/dev/sdc"},
		"raid sistem": {raid("/"), "/dev/sdd"},
		"raid data":   {raid("/mnt/r"), "/dev/sdb /dev/sdc /dev/sdd"},
	} {
		if got := paths(parse(t, c.nodes...)); got != c.want {
			t.Errorf("%s bersarang: %q, want %q", name, got, c.want)
		}
		if got := paths(parse(t, flatten(nil, c.nodes, true)...)); got != c.want {
			t.Errorf("%s datar: %q, want %q", name, got, c.want)
		}
		// Anak sebelum induk tidak boleh mengubah hasil.
		rev := flatten(nil, c.nodes, true)
		slices.Reverse(rev)
		got := strings.Fields(paths(parse(t, rev...)))
		slices.Sort(got)
		if strings.Join(got, " ") != c.want {
			t.Errorf("%s datar terbalik: %q, want %q", name, got, c.want)
		}
	}
}

func TestFlatWithoutPKNAME(t *testing.T) {
	// Partisi masih bisa dikenali dari namanya.
	nodes := []m{usb("/dev/sdb", node("/dev/sdb1", "part", mounted("/"))), usb("/dev/sdc")}
	if got := paths(parse(t, flatten(nil, nodes, false)...)); got != "/dev/sdc" {
		t.Errorf("partisi: %q", got)
	}
	// LV sistem tanpa induk yang pasti: tidak ada yang boleh tampil.
	if got := paths(parse(t, flatten(nil, luksLVM(), false)...)); got != "" {
		t.Errorf("lvm: %q", got)
	}
	// pkname menunjuk induk yang tidak ada.
	orphan := node("/dev/mapper/r", "lvm", m{"pkname": "dm-9", "mountpoints": []any{"/"}})
	if got := paths(parse(t, usb("/dev/sdb"), orphan)); got != "" {
		t.Errorf("induk hilang: %q", got)
	}
}

func TestPoolMembers(t *testing.T) {
	btrfs := func(uuid string, mp any) m {
		return node("/dev/sdb1", "part", m{"fstype": "btrfs", "uuid": uuid, "mountpoints": []any{mp}})
	}
	root := node("/dev/sda", "disk", m{"tran": "sata", "fstype": "btrfs", "uuid": "U1", "mountpoints": []any{"/"}})
	for name, c := range map[string]struct {
		part m
		ok   bool
	}{
		"btrfs anggota root": {btrfs("U1", nil), false},
		"btrfs lain":         {btrfs("U2", nil), true},
		"zfs":                {node("/dev/sdb1", "part", m{"fstype": "zfs_member"}), false},
		"pv tanpa lv":        {node("/dev/sdb1", "part", m{"fstype": "LVM2_member"}), false},
		"pv dengan lv data": {node("/dev/sdb1", "part", m{"fstype": "LVM2_member"},
			node("/dev/mapper/d", "lvm", nil)), true},
	} {
		if got := len(parse(t, root, usb("/dev/sdb", c.part))) == 1; got != c.ok {
			t.Errorf("%s: lolos=%v, want %v", name, got, c.ok)
		}
	}
}

func TestFields(t *testing.T) {
	disk := usb("/dev/sdb",
		node("/dev/sdb2", "part", m{"label": "  b\x1b[31m \u202e x\n", "mountpoints": []any{"/mnt/z", "/mnt/a", "/mnt/a", nil}},
			node("/dev/mapper/c", "crypt", m{"label": "dalam", "mountpoints": []any{"/media/u/c"}},
				node("/dev/mapper/c1", "part", nil))),
		node("/dev/sdb1", "part", m{"label": "dalam", "mountpoints": []any{"/mnt/a"}}),
		node("/dev/sdb3", "part", m{"label": "\x07  "}),
	)
	disk["model"] = "\tFlash\x00  Disk \x7f"
	disk["serial"] = nil
	got := parse(t, disk, disk)
	want := []Device{{
		Path: "/dev/sdb", Model: "Flash Disk", Size: 1000,
		Labels:    []string{"b[31m x", "dalam"},
		Mounts:    []string{"/media/u/c", "/mnt/a", "/mnt/z"},
		PartPaths: []string{"/dev/sdb1", "/dev/sdb2", "/dev/sdb3"},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v\nwant %#v", got, want)
	}
}

func TestAllNull(t *testing.T) {
	n := node("/dev/sdb", "disk", nil)
	for k := range n {
		n[k] = nil
	}
	if got := paths(parse(t, n, usb("/dev/sdc"))); got != "/dev/sdc" {
		t.Errorf("%q", got)
	}
}

func TestParseBroken(t *testing.T) {
	for _, in := range []string{"", "{", "null", "{}", `{"blockdevices":null}`,
		`{"blockdevices":[null]}`,
		`{"blockdevices":[{"path":"/dev/sdb","type":"disk","tran":"usb","ro":false,"size":1}]}`,
		`{"blockdevices":[{"path":"/dev/sdb","ro":"ya","mountpoints":[]}]}`,
		`{"blockdevices":[{"path":"/dev/sdb","size":"28G","mountpoints":[]}]}`,
	} {
		if devs, err := Parse([]byte(in)); err == nil {
			t.Errorf("%s: tanpa error, %v", in, devs)
		}
	}
	devs, err := Parse([]byte(`{"blockdevices":[]}`))
	if err != nil || len(devs) != 0 {
		t.Errorf("daftar kosong: %v %v", devs, err)
	}
}

func TestContents(t *testing.T) {
	a, b, out := t.TempDir(), t.TempDir(), t.TempDir()
	write := func(dir string, names ...string) {
		for _, n := range names {
			if err := os.WriteFile(filepath.Join(dir, n), nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	write(a, "b\x1bb", "z", "System Volume Information", "\x01")
	write(b, "a", "z", "lost+found", "nested")
	write(out, "rahasia")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(out, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(out, filepath.Join(a, "ln")); err != nil {
		t.Fatal(err)
	}
	got := Contents(Device{Mounts: []string{a, b, link, "[SWAP]", "relatif", "/tidak/ada", filepath.Join(a, "z")}})
	want := []string{"a", "bb", "ln", "nested", "z"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q want %q", got, want)
	}

	many := t.TempDir()
	for i := 29; i >= 0; i-- {
		write(many, fmt.Sprintf("f%02d", i))
	}
	got = Contents(Device{Mounts: []string{many}})
	if len(got) != 20 || got[0] != "f00" || got[19] != "f19" {
		t.Errorf("batas 20: %q", got)
	}
	if got := Contents(Device{}); len(got) != 0 {
		t.Errorf("tanpa mount: %q", got)
	}
}

func TestListCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := List(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
}

// rootDisks menelusuri /sys untuk mencari disk di bawah "/", terpisah dari lsblk.
func rootDisks(t *testing.T) []string {
	b, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		t.Skip(err)
	}
	var source string
	for _, line := range strings.Split(string(b), "\n") {
		before, after, ok := strings.Cut(line, " - ")
		f, g := strings.Fields(before), strings.Fields(after)
		if ok && len(f) > 4 && len(g) > 1 && f[4] == "/" {
			source = g[1]
		}
	}
	dev, err := filepath.EvalSymlinks(source)
	if err != nil || !strings.HasPrefix(dev, "/dev/") {
		t.Skipf("sumber / bukan perangkat blok")
	}
	var disks []string
	var walk func(name string)
	walk = func(name string) {
		sys, err := filepath.EvalSymlinks("/sys/class/block/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(sys + "/partition"); err == nil {
			walk(filepath.Base(filepath.Dir(sys)))
			return
		}
		slaves, _ := os.ReadDir(sys + "/slaves")
		for _, s := range slaves {
			walk(s.Name())
		}
		if len(slaves) == 0 {
			disks = append(disks, "/dev/"+name)
		}
	}
	walk(filepath.Base(dev))
	return disks
}

func TestListLive(t *testing.T) {
	if _, err := lsblkPath(); err != nil {
		t.Skip(err)
	}
	devs, err := List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	disks := rootDisks(t)
	for _, d := range devs {
		if slices.Contains(d.Mounts, "/") || slices.Contains(disks, d.Path) {
			t.Error("List memuat perangkat yang me-mount /")
		}
	}
}
