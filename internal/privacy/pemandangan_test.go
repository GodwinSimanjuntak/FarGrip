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
	list, sheet := "👨‍👩‍👧\n😴\n🔥\n漢", make([]byte, 4*markBytes)
	for i := range sheet {
		sheet[i] = byte(scHash(int32(i)) >> 7)
		if i >= 3*markBytes && i%4 != 3 { // huruf satu warna: mengikuti warna tulisannya
			sheet[i] = 255
		}
	}
	if err := Pics.Put("00112233445566778899", sheet); err != nil {
		t.Fatal(err)
	}
	marks := readMarks(list, "00112233445566778899")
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
		// yang ditulis orangnya: panjang, beremoji, dan hanya sebagian
		mine := sceneText{Title: "Jangan disentuh 😴🔥, lagi render video buat besok pagi. Terima kasih 👨‍👩‍👧!", Sub: "漢 {$5 \\ 10%} ~^`" + strings.Repeat(" lagi dipakai 😴", 12), Day: text.Day, Marks: marks}
		shots = append(shots, shot{Name: name, W: 480, H: 270, T: 7000, O: mine}, shot{Name: name, W: 683, H: 384, T: 8000, O: sceneText{Title: "🔥 Hai", Marks: marks}},
			shot{Name: name, W: 480, H: 270, T: 9000, O: sceneText{Sub: "😴", Marks: marks}}, shot{Name: name, W: 192, H: 108, T: 9000, O: sceneText{Title: mine.Title, Sub: mine.Sub, Marks: marks, Mini: true}})
	}
	for i := range 20 * len(scenes) { // saat sembarang: petir, bintang jatuh, kedipan, dan pergantian yang jarang terkena di atas
		name, size := slices.Sorted(maps.Keys(scenes))[i%len(scenes)], [][2]int{{480, 270}, {270, 480}, {640, 360}}[i%3]
		at := scRnd(i, 900, sceneLoop)
		if name == "terminal" && i%2 == 0 { // sesaat sebelum mulai lagi
			at = at/26000*26000 + 24600 + scRnd(i, 901, 1400)
		}
		shots = append(shots, shot{Name: name, W: size[0], H: size[1], T: at, O: text})
	}
	in, _ := json.Marshal(map[string]any{"shots": shots, "sheet": sheet}) // sheet: base64
	js := `
global.SCENE_DATA = require('./web/pemandangan-data.js');
const P = require('./web/pemandangan.js'), { shots, sheet } = JSON.parse(require('fs').readFileSync(0, 'utf8')), raw = Buffer.from(sheet, 'base64'), one = 4 * (81 + 324 + 729);
const mark = (m, i) => {
  const p = raw.subarray(i * one, (i + 1) * one), px = [p.subarray(0, 324), p.subarray(324, 1620), p.subarray(1620)];
  return { k: m.K, px, flat: px.every((q) => { for (let j = 0; j < q.length; j += 4) if (q[j + 3] && (q[j] & q[j + 1] & q[j + 2]) !== 255) return false; return true; }) };
};
if (JSON.stringify([...P.names].sort()) !== JSON.stringify([...new Set(shots.map((s) => s.Name))].sort())) throw new Error('nama pemandangannya tidak sama: ' + P.names);
for (const s of shots) {
  const o = s.O, d = P.draw(s.Name, s.W, s.H, s.T, { title: o.Title, sub: o.Sub, day: o.Day, now: o.Now, mini: o.Mini, marks: (o.Marks || []).map(mark) });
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

// Geraknya tidak terlihat sebagai rekaman yang diputar berulang: sesudah selang berapa pun, dari satu setengah sampai 36 detik, titik yang bergerak tidak kembali ke
// susunan yang sama. (Uap kopi dan huruf Z kucingnya dulu persis berulang tiap 3 dan 4 detik.) Cincin titik di layar pembaruan memang berputar.
func TestScenesDontLoop(t *testing.T) {
	const w, h, step, lags = 160, 90, 100, 360
	gray := func(c uint32) int { return int(c>>16&255)*3 + int(c>>8&255)*6 + int(c&255) }
	for name := range scenes {
		if slices.Contains([]string{"update", "bsod", "jam"}, name) { // hanya persen, atau jamnya, yang berubah
			continue
		}
		starts := []int{0, 47, 101}
		film := make([][]uint32, lags+starts[2]+1)
		for i := range film {
			film[i] = make([]uint32, w*h)
			drawScene(film[i], name, w, h, 700_000+i*step, sceneText{Sub: scIf(name == "terminal", "SATU DUA TIGA", "")})
		}
		var moving []int
		for k := range w * h {
			lo, hi := 1<<20, 0
			for i := 0; i < len(film); i += 7 {
				lo, hi = min(lo, gray(film[i][k])), max(hi, gray(film[i][k]))
			}
			if hi-lo > 150 {
				moving = append(moving, k)
			}
		}
		away := make([]int, 0, lags) // seberapa jauh gambarnya dari yang selang detik sebelumnya
		for lag := 15; lag <= lags; lag++ {
			sum := 0
			for _, i := range starts {
				for _, k := range moving {
					d := gray(film[i][k]) - gray(film[i+lag][k])
					sum += max(d, -d)
				}
			}
			away = append(away, sum)
		}
		usual := slices.Sorted(slices.Values(away))[len(away)/2]
		if closest := slices.Min(away); len(moving) < 20 || closest*100 < usual*35 {
			t.Errorf("%s: sesudah %.1f detik gambarnya nyaris sama lagi (beda %d%% dari biasanya, %d titik bergerak)", name, float64(slices.Index(away, closest)+15)*step/1000, closest*100/max(1, usual), len(moving))
		}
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
		{OverlaySpec{Scene: "akuarium"}, 30 * time.Millisecond},
		{OverlaySpec{Scene: "jam"}, 30 * time.Millisecond},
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
	for took, want := range map[time.Duration]time.Duration{0: sceneEvery, 6 * time.Millisecond: 30 * time.Millisecond, 20 * time.Millisecond: 100 * time.Millisecond, time.Second: 5 * time.Second} {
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
