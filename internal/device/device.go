// Package device mendaftar USB yang boleh dihapus. Kalau ragu, perangkat tidak
// ditampilkan.
package device

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
)

type Device struct {
	Path, Model, Serial       string
	Size                      int64
	Labels, Mounts, PartPaths []string
}

// lsblkArgs: PKNAME, KNAME, dan --tree memastikan hubungan induk-anak; FSTYPE dan
// UUID dipakai untuk kumpulan multi-disk yang mount point-nya hanya muncul di
// satu anggota.
var lsblkArgs = []string{"-J", "-b", "--tree=PATH", "-o",
	"PATH,KNAME,PKNAME,SIZE,TYPE,TRAN,RM,RO,MODEL,SERIAL,LABEL,FSTYPE,UUID,MOUNTPOINTS"}

var (
	diskPath = regexp.MustCompile(`^/dev/sd[a-z]+$`)
	partName = regexp.MustCompile(`^(?:(/dev/sd[a-z]+)[0-9]+|(/dev/(?:nvme[0-9]+n|mmcblk)[0-9]+)p[0-9]+)$`)
)

// Mount point yang menandakan perangkat dipakai sistem, termasuk turunannya.
// /cdrom dan /run/live adalah media sistem live.
var systemDirs = []string{"/boot", "/efi", "/usr", "/var", "/home", "/etc", "/opt", "/srv", "/tmp", "/nix",
	"/cdrom", "/run/live"}

type lsblkNode struct {
	Path, Kname, Pkname, Type, Tran, Model, Serial, Label, Fstype, UUID *string

	Size        lsSize
	RO          lsBool
	Mountpoints json.RawMessage
	Mountpoint  json.RawMessage // lsblk lama
	Children    []*lsblkNode
}

// lsBool menerima true/false, "0"/"1", dan null (ok tetap false).
type lsBool struct{ v, ok bool }

func (b *lsBool) UnmarshalJSON(data []byte) error {
	switch string(data) {
	case "null":
		*b = lsBool{}
	case "true", "1", `"1"`:
		*b = lsBool{v: true, ok: true}
	case "false", "0", `"0"`:
		*b = lsBool{ok: true}
	default:
		return fmt.Errorf("nilai boolean tidak dikenal: %s", data)
	}
	return nil
}

// lsSize menerima angka, string angka, dan null (menjadi 0).
type lsSize int64

func (s *lsSize) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		*s = 0
		return nil
	}
	n, err := strconv.ParseInt(string(bytes.Trim(data, `"`)), 10, 64)
	if err != nil || n < 0 {
		return fmt.Errorf("ukuran tidak dikenal: %s", data)
	}
	*s = lsSize(n)
	return nil
}

// blockDev menggabungkan semua kemunculan satu perangkat.
type blockDev struct {
	path, pkname, typ, model, serial, fstype, uuid string
	size                                           int64
	notUSB                                         bool // salah satu kemunculan tidak memenuhi syarat disk
	mounts, labels                                 []string
	parents, children                              map[string]bool
}

type graph struct {
	devs  map[string]*blockDev
	names map[string]string // nama kernel -> kunci devs
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func (g *graph) add(n *lsblkNode, parent string) error {
	if n == nil {
		return errors.New("entri perangkat kosong")
	}
	points, err := n.mounts()
	if err != nil {
		return err
	}
	key := str(n.Path)
	if key == "" {
		key = "?" + strconv.Itoa(len(g.devs))
	}
	d := g.devs[key]
	if d == nil {
		d = &blockDev{path: str(n.Path), typ: str(n.Type), model: str(n.Model), serial: str(n.Serial),
			size: int64(n.Size), parents: map[string]bool{}, children: map[string]bool{}}
		g.devs[key] = d
	}
	if str(n.Type) != "disk" || str(n.Tran) != "usb" || !n.RO.ok || n.RO.v || n.Size <= 0 {
		d.notUSB = true
	}
	if v := str(n.Fstype); v != "" {
		d.fstype = v
	}
	if v := str(n.UUID); v != "" {
		d.uuid = v
	}
	d.mounts = append(d.mounts, points...)
	d.labels = append(d.labels, str(n.Label))
	if name := str(n.Kname); name != "" {
		g.names[name] = key
	} else if d.path != "" {
		g.names[path.Base(d.path)] = key
	}
	if parent != "" {
		g.link(parent, key)
	} else if v := str(n.Pkname); v != "" {
		// Diselesaikan setelah semua nama terkumpul. Satu perangkat bisa punya
		// banyak induk pada keluaran datar, jadi setiap induk dicatat.
		d.pkname += v + "\n"
	}
	for _, c := range n.Children {
		if err := g.add(c, key); err != nil {
			return err
		}
	}
	return nil
}

func (g *graph) link(parent, child string) {
	g.devs[parent].children[child] = true
	g.devs[child].parents[parent] = true
}

func (n *lsblkNode) mounts() ([]string, error) {
	if n.Mountpoints == nil && n.Mountpoint == nil {
		return nil, errors.New("kolom mountpoints tidak ada")
	}
	var many []*string
	var one *string
	if n.Mountpoints != nil {
		if err := json.Unmarshal(n.Mountpoints, &many); err != nil {
			return nil, err
		}
	}
	if n.Mountpoint != nil {
		if err := json.Unmarshal(n.Mountpoint, &one); err != nil {
			return nil, err
		}
	}
	var out []string
	for _, p := range append(many, one) {
		if str(p) != "" {
			out = append(out, *p)
		}
	}
	return out, nil
}

// resolve menghubungkan anak ke induk pada keluaran datar.
func (g *graph) resolve() {
	for key, d := range g.devs {
		for _, name := range strings.Fields(d.pkname) {
			if parent, ok := g.names[name]; ok {
				g.link(parent, key)
			}
		}
		if len(d.parents) == 0 && d.pkname == "" && d.typ == "part" {
			if m := partName.FindStringSubmatch(d.path); m != nil {
				if _, ok := g.devs[m[1]+m[2]]; ok {
					g.link(m[1]+m[2], key)
				}
			}
		}
	}
}

// tree mengembalikan perangkat beserta semua turunannya.
func (g *graph) tree(key string) []*blockDev {
	seen := map[string]bool{key: true}
	queue := []string{key}
	var out []*blockDev
	for i := 0; i < len(queue); i++ {
		d := g.devs[queue[i]]
		out = append(out, d)
		for c := range d.children {
			if !seen[c] {
				seen[c] = true
				queue = append(queue, c)
			}
		}
	}
	return out
}

func isSystemMount(p string) bool {
	if p == "[SWAP]" {
		return true
	}
	p = path.Clean(p)
	return p == "/" || slices.ContainsFunc(systemDirs, func(dir string) bool {
		return p == dir || strings.HasPrefix(p, dir+"/")
	})
}

// inUse menandai perangkat yang dipakai sistem, atau yang pemakaiannya tidak
// bisa dipastikan dari keluaran lsblk.
func (g *graph) inUse() map[*blockDev]bool {
	used := map[*blockDev]bool{}
	pools := map[string]bool{} // UUID filesystem multi-disk milik sistem
	for _, d := range g.devs {
		if slices.ContainsFunc(d.mounts, isSystemMount) {
			used[d] = true
			if multiDevice(d.fstype) && d.uuid != "" {
				pools[d.uuid] = true
			}
		}
	}
	for _, d := range g.devs {
		switch {
		case multiDevice(d.fstype) && pools[d.uuid]:
			used[d] = true
		case d.fstype == "zfs_member":
			used[d] = true // ZFS tidak terlihat di mountpoints lsblk
		case d.fstype == "LVM2_member" && len(d.children) == 0:
			used[d] = true // bisa jadi anggota VG sistem yang belum berisi LV
		}
	}
	return used
}

func multiDevice(fstype string) bool { return fstype == "btrfs" || fstype == "bcachefs" }

// Parse membaca keluaran `lsblk -J` dan hanya mengembalikan USB yang aman dihapus.
func Parse(lsblkJSON []byte) ([]Device, error) {
	var out struct {
		Blockdevices []*lsblkNode
	}
	if err := json.Unmarshal(lsblkJSON, &out); err != nil {
		return nil, fmt.Errorf("keluaran lsblk rusak: %w", err)
	}
	if out.Blockdevices == nil {
		return nil, errors.New("keluaran lsblk tidak memuat blockdevices")
	}
	g := &graph{devs: map[string]*blockDev{}, names: map[string]string{}}
	for _, n := range out.Blockdevices {
		if err := g.add(n, ""); err != nil {
			return nil, fmt.Errorf("keluaran lsblk rusak: %w", err)
		}
	}
	g.resolve()
	used := g.inUse()
	isUsed := func(d *blockDev) bool { return used[d] }

	var devs []Device
	for key, d := range g.devs {
		if len(d.parents) == 0 {
			// Turunan tanpa induk yang pasti tetapi dipakai sistem bisa berada
			// di USB mana saja, jadi tidak ada yang boleh ditampilkan.
			if d.typ != "disk" && d.typ != "loop" && d.typ != "rom" && slices.ContainsFunc(g.tree(key), isUsed) {
				return nil, nil
			}
		}
		if d.notUSB || !diskPath.MatchString(d.path) {
			continue
		}
		tree := g.tree(key)
		if slices.ContainsFunc(tree, isUsed) {
			continue
		}
		dev := Device{Path: d.path, Model: clean(d.model), Serial: clean(d.serial), Size: d.size}
		for _, t := range tree {
			dev.Mounts = append(dev.Mounts, t.mounts...)
			for _, l := range t.labels {
				if l = clean(l); l != "" {
					dev.Labels = append(dev.Labels, l)
				}
			}
		}
		for c := range d.children {
			if child := g.devs[c]; child.typ == "part" && child.path != "" {
				dev.PartPaths = append(dev.PartPaths, child.path)
			}
		}
		dev.Labels = unique(dev.Labels)
		dev.Mounts = unique(dev.Mounts)
		dev.PartPaths = unique(dev.PartPaths)
		devs = append(devs, dev)
	}
	slices.SortFunc(devs, func(a, b Device) int { return strings.Compare(a.Path, b.Path) })
	return devs, nil
}

func unique(s []string) []string {
	slices.Sort(s)
	return slices.Compact(s)
}

// dropControl membuang karakter kontrol dan format (termasuk pembalik arah teks).
func dropControl(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
}

// clean merapikan teks dari perangkat sebelum tampil di UI.
func clean(s string) string {
	s = dropControl(strings.Join(strings.Fields(s), " "))
	return strings.Join(strings.Fields(s), " ")
}

// lsblkPath sengaja tidak memakai PATH karena paket ini juga dipakai proses root.
func lsblkPath() (string, error) {
	for _, p := range []string{"/usr/bin/lsblk", "/bin/lsblk"} {
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() {
			return p, nil
		}
	}
	return "", fmt.Errorf("lsblk tidak ditemukan di /usr/bin atau /bin: %w", fs.ErrNotExist)
}

// List menjalankan lsblk dan mengembalikan USB yang aman dihapus.
func List(ctx context.Context) ([]Device, error) {
	bin, err := lsblkPath()
	if err != nil {
		return nil, err
	}
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, bin, lsblkArgs...)
	cmd.Env = []string{"LC_ALL=C"}
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("membaca daftar perangkat dihentikan: %w", ctx.Err())
		}
		return nil, fmt.Errorf("menjalankan lsblk gagal: %w: %s", err, clean(stderr.String()))
	}
	return Parse(stdout.Bytes())
}

const maxContents = 20

// Contents mengembalikan nama teratas di partisi d yang sedang ter-mount.
// Partisi yang tidak bisa dibaca dilewati.
func Contents(d Device) []string {
	var names []string
	for _, mount := range d.Mounts {
		if !path.IsAbs(mount) {
			continue
		}
		// O_NOFOLLOW dan O_DIRECTORY: symlink dan FIFO tidak dibuka.
		dir, err := os.OpenFile(mount, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
		if err != nil {
			continue
		}
		entries, _ := dir.Readdirnames(-1)
		dir.Close()
		for _, name := range entries {
			name = dropControl(name)
			if name != "" && name != "System Volume Information" && name != "lost+found" {
				names = append(names, name)
			}
		}
	}
	names = unique(names)
	return names[:min(len(names), maxContents)]
}
