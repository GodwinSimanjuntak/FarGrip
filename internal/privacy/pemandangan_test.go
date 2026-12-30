package privacy

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"fargrip/internal/testkit"
)

// Gambar di PC (Go) dan di pengontrol (JS) harus sama persis: yang dipilih di dialog adalah yang tampil di layar.
func TestScenesMatch(t *testing.T) {
	testkit.InRepo(t)
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("perlu node")
	}
	type shot struct {
		Name        string
		W, H, T     int
		O           sceneText
		wantVisible bool
	}
	text := sceneText{Title: "This PC is being used remotely…", Sub: "[04:03:02] ANY KEY? 42% done.\n\nSee you — soon.", Day: "Rabu, 30 Desember 2026", Now: [3]int{21, 38, 7}}
	var shots []shot
	for _, name := range slices.Sorted(maps.Keys(scenes)) {
		for i, at := range []int{0, 130, 4321, 61_007, 3_599_999, sceneLoop + 777, int(sceneStill.Milliseconds())} { // 130: matanya tertutup
			o := text
			o.Now[2] += i
			size := [][2]int{{480, 270}, {512, 384}, {270, 480}, {331, 187}, {480, 270}, {100, 80}, {480, 270}}[i]
			shots = append(shots, shot{Name: name, W: size[0], H: size[1], T: at, O: o})
		}
		mini := text
		mini.Mini = true
		shots = append(shots, shot{Name: name, W: 192, H: 108, T: 15_000, O: mini}, shot{Name: name, W: 480, H: 270, T: 999, O: sceneText{}})
	}
	in, _ := json.Marshal(shots)
	js := `
global.SCENE_DATA = require('./web/pemandangan-data.js');
const P = require('./web/pemandangan.js'), shots = JSON.parse(require('fs').readFileSync(0, 'utf8'));
if (JSON.stringify([...P.names].sort()) !== JSON.stringify([...new Set(shots.map((s) => s.Name))].sort())) throw new Error('nama pemandangannya tidak sama: ' + P.names);
for (const s of shots) {
  const o = s.O, d = P.draw(s.Name, s.W, s.H, s.T, { title: o.Title, sub: o.Sub, day: o.Day, now: o.Now, mini: o.Mini });
  const b = Buffer.alloc(d.p.length * 4);
  d.p.forEach((c, i) => b.writeUInt32LE((c & 0xffffff) >>> 0, i * 4));
  console.log(require('crypto').createHash('sha256').update(b).digest('hex'));
}`
	cmd := exec.Command(node, "-e", js)
	cmd.Stdin = strings.NewReader(string(in))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	want := strings.Fields(string(out))
	if len(want) != len(shots) {
		t.Fatalf("%d gambar dari JS, harusnya %d", len(want), len(shots))
	}
	for i, s := range shots {
		p := make([]uint32, s.W*s.H)
		if !drawScene(p, s.Name, s.W, s.H, s.T, s.O) {
			t.Fatalf("%s tidak tergambar", s.Name)
		}
		b := make([]byte, 0, len(p)*4)
		for _, c := range p {
			b = binary.LittleEndian.AppendUint32(b, c)
		}
		if sum := sha256.Sum256(b); hex.EncodeToString(sum[:]) != want[i] {
			t.Errorf("%s %dx%d pada %d ms (mini %v): gambarnya beda dengan web/pemandangan.js", s.Name, s.W, s.H, s.T, s.O.Mini)
		}
	}
}

// Ukuran apa pun dan teks apa pun dari pengontrol tidak boleh menjatuhkan layar privasi.
func TestScenesSurvive(t *testing.T) {
	long := strings.Repeat("panjang sekali ", 40)
	for name := range scenes {
		for _, size := range [][2]int{{1, 1}, {2, 90}, {90, 2}, {17, 13}, {40, 30}, {64, 48}, {480, 60}, {60, 480}, {959, 300}} {
			for _, o := range []sceneText{{}, {Title: long, Sub: long, Day: long}, {Title: "%", Sub: "100%\n\n\n%%", Mini: true}, {Title: "\x00\xff漢字", Sub: "\n"}} {
				drawScene(make([]uint32, size[0]*size[1]), name, size[0], size[1], 123_456, o)
			}
		}
	}
	if drawScene(make([]uint32, 100), "tidak ada", 10, 10, 0, sceneText{}) || drawScene(make([]uint32, 99), "logo", 10, 10, 0, sceneText{}) {
		t.Error("nama yang tidak dikenal atau penampung yang kurang besar harus ditolak")
	}
}

func TestSceneGridAndDay(t *testing.T) {
	for _, c := range []struct{ w, h, z, gw, gh int }{{1920, 1080, 4, 480, 270}, {1366, 768, 2, 683, 384}, {3840, 2160, 8, 480, 270}, {1080, 1920, 2, 540, 960}, {1024, 768, 2, 512, 384}, {800, 600, 1, 800, 600}, {320, 200, 1, 320, 200}} {
		if z, gw, gh := sceneGrid(c.w, c.h); z != c.z || gw != c.gw || gh != c.gh {
			t.Errorf("%dx%d = %d, %dx%d", c.w, c.h, z, gw, gh)
		}
	}
	at := time.Date(2026, 12, 30, 1, 2, 3, 0, time.UTC)
	if a, b := sceneDay(at, false), sceneDay(at, true); a != "Rabu, 30 Desember 2026" || b != "Wednesday, 30 December 2026" {
		t.Error(a, b)
	}
}

// "Jangan putar animasi": gambarnya satu saja, kecuali jamnya, yang berganti tepat sesudah detiknya. Saat yang digambar sama di kedua sisi.
func TestSceneStill(t *testing.T) {
	now := time.Date(2026, 12, 30, 1, 2, 3, 400_000_000, time.UTC)
	for _, c := range []struct {
		sp   OverlaySpec
		want time.Duration
	}{
		{OverlaySpec{Scene: "akuarium", Still: true}, 0},
		{OverlaySpec{Scene: "jam", Still: true}, 610 * time.Millisecond},
		{OverlaySpec{Scene: "akuarium"}, 60 * time.Millisecond},
		{OverlaySpec{Scene: "jam"}, 60 * time.Millisecond},
	} {
		if got := c.sp.next(now, 6*time.Millisecond); got != c.want {
			t.Errorf("%+v: %v, harusnya %v", c.sp, got, c.want)
		}
	}
	if !strings.Contains(testkit.GoSource(t, "web/pemandangan.js"), fmt.Sprintf("STILL: %d,", sceneStill.Milliseconds())) {
		t.Errorf("Pemandangan.STILL di web/pemandangan.js bukan %d", sceneStill.Milliseconds())
	}
}

func TestSceneNext(t *testing.T) {
	for took, want := range map[time.Duration]time.Duration{0: sceneEvery, 6 * time.Millisecond: 60 * time.Millisecond, 20 * time.Millisecond: 100 * time.Millisecond, time.Second: 5 * time.Second} {
		if got := sceneNext(took); got != want {
			t.Errorf("menggambar %v, jedanya %v, harusnya %v", took, got, want)
		}
	}
}

func TestScenePercent(t *testing.T) {
	for in, want := range map[string]string{"42% complete": "7% complete", "a 30% b": "a 7% b", "%": "%", "tanpa": "tanpa", "x% 5%": "x% 5%"} {
		if got := scPercent(in, 7); got != want {
			t.Errorf("%q = %q", in, got)
		}
	}
}

func BenchmarkScenes(b *testing.B) {
	for _, name := range slices.Sorted(maps.Keys(scenes)) {
		b.Run(fmt.Sprint(name), func(b *testing.B) {
			p := make([]uint32, 480*270)
			for i := range b.N {
				drawScene(p, name, 480, 270, 5000+i*66, sceneText{Title: "This PC is out of range.", Sub: "Estimated landing: soon."})
			}
		})
	}
}
