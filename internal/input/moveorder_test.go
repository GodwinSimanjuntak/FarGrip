package input

import (
	"fmt"
	"math/rand"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Kanal gerak mouse: yang terbaru menang, dan klik tidak pernah didahului atau diikuti gerakan dari sisi yang salah.
func TestMoveOrder(t *testing.T) {
	for name, c := range map[string]struct {
		in   []string // "I" = kanal input, "G" = kanal gerak mouse
		want string
	}{
		"gerakan lama yang datang terlambat dibuang": {
			[]string{`G["m",0.1,0,1,0]`, `G["m",0.3,0,3,0]`, `G["m",0.2,0,2,0]`}, `m0.1 m0.3`},
		"gerakan sebelum klik datang sesudah kliknya": {
			[]string{`I["m",0.5,0,2]`, `I["b",0,1]`, `G["m",0.4,0,1,0]`}, `m0.5 b`},
		"gerakan sebelum klik datang di antara posisi klik dan kliknya": {
			[]string{`I["m",0.5,0,2]`, `G["m",0.4,0,1,0]`, `I["b",0,1]`}, `m0.5 b`},
		"gerakan sesudah klik mendahului kliknya": {
			[]string{`G["m",0.8,0,4,1]`, `G["m",0.7,0,3,1]`, `I["m",0.5,0,2]`, `I["b",0,1]`}, `m0.5 b m0.8`},
		"gerakan menunggu semua pesan sebelumnya": {
			[]string{`G["m",0.8,0,2,2]`, `I["m",0.5,0,1]`, `I["b",0,1]`, `I["b",0,0]`}, `m0.5 b b m0.8`},
		"tombol yang ditahan dan isi clipboard tidak ditunggu, dan tidak membuang gerakan": {
			[]string{`I["k","KeyW",1]`, `G["m",0.1,0,1,1]`, `I["k","KeyW",1,1]`, `G["m",0.2,0,2,1]`, `I["c","teks"]`, `G["m",0.3,0,3,1]`,
				`G["m",0.4,0,4,2]`, `I["k","KeyW",0]`}, `k m0.1 k m0.2 c m0.3 k m0.4`},
		"posisi terakhir dikirim ulang: hanya bila hilang": {
			[]string{`G["m",0.1,0,1,0]`, `I["m",0.1,0,1]`, `I["m",0.2,0,2]`}, `m0.1 m0.2`},
		"pengontrol versi lama: semua apa adanya": {
			[]string{`I["m",0.2,0]`, `I["m",0.1,0]`, `I["b",0,1]`, `I["r",5,-3]`, `I["m",0.1,0]`}, `m0.2 m0.1 b r5,-3 m0.1`},
		"gerak relatif yang hilang terbawa berikutnya": {
			[]string{`G["R",5,0,1,0]`, `G["R",30,-7,4,0]`, `G["R",12,0,2,0]`, `I["R",31,-7,5]`}, `r5,0 r25,-7 r1,0`},
		"gerak relatif: pecahan piksel tidak hilang": {
			[]string{`G["R",0.6,0,1,0]`, `G["R",1.2,0,2,0]`, `G["R",1.8,-0.5,3,0]`, `G["R",2.4,-1,4,0]`}, `r1,0 r1,-1`},
		"gerak relatif lebih besar dari satu pesan": {
			[]string{`G["R",25000,-3,1,0]`}, `r10000,-3 r10000,0 r5000,0`},
		"angka yang tidak masuk akal tidak menggantung": {
			[]string{`G["R",1e300,0,1,0]`}, strings.TrimSpace(strings.Repeat("r10000,0 ", 10))},
		"kanal gerak mouse hanya untuk gerakan": {
			[]string{`G["b",0,1]`, `G["k","KeyA",1]`, `G["r",5,5]`, `G{}`, `I["b",0,1]`}, `b`},
	} {
		var o MoveOrder
		var got []string
		handle := func(d []byte) {
			m, _ := ParseInputMsg(d)
			switch m.Op {
			case "m":
				got = append(got, fmt.Sprint("m", m.N[0]))
			case "r":
				got = append(got, fmt.Sprintf("r%v,%v", m.N[0], m.N[1]))
			default:
				got = append(got, m.Op)
			}
		}
		for _, s := range c.in {
			if s[0] == 'I' {
				o.Input([]byte(s[1:]), handle)
			} else {
				o.Move([]byte(s[1:]), handle)
			}
		}
		if g := strings.Join(got, " "); g != c.want {
			t.Errorf("%s: %q, seharusnya %q", name, g, c.want)
		}
	}
}

// Jalur yang kehilangan 20% gerakan dan mengacak urutannya: tiap klik tetap jatuh di posisi pengguna mengklik, dan jumlah gerak
// relatif di tiap klik dan di akhir sama persis. Pengirimnya mengikuti sendMove di web/app.js.
func TestMoveOrderLossy(t *testing.T) {
	for _, op := range []string{"m", "R"} {
		type pkt struct {
			at   int
			move bool
			data string
		}
		rnd := rand.New(rand.NewSource(1))
		var line []pkt
		var want, got []float64
		pos, seq, acts, free, lost := 0.0, 0, 0, 0, 0
		reliable := func(now int, data string) { // berurutan; yang hilang menahan pesan andal sesudahnya
			at := now + rnd.Intn(3)
			if rnd.Intn(5) == 0 {
				at += 40
			}
			free = max(free, at)
			line = append(line, pkt{free, false, data})
		}
		settle := func(now int) { reliable(now, fmt.Sprintf(`["%s",%v,0,%d]`, op, pos, seq)) }
		for i := 1; i <= 5000; i++ {
			pos += float64(1 + rnd.Intn(9))
			seq++
			if rnd.Intn(5) == 0 {
				lost++
			} else {
				line = append(line, pkt{i + rnd.Intn(8), true, fmt.Sprintf(`["%s",%v,0,%d,%d]`, op, pos, seq, acts)})
			}
			if rnd.Intn(10) == 0 {
				settle(i)
				reliable(i, `["b",0,`+strconv.Itoa(acts%2)+`]`)
				acts++
				want = append(want, pos)
			}
		}
		settle(5001)
		want = append(want, pos)
		slices.SortStableFunc(line, func(a, b pkt) int { return a.at - b.at })

		var o MoveOrder
		at := 0.0
		handle := func(d []byte) {
			switch m, _ := ParseInputMsg(d); m.Op {
			case "m":
				at = m.N[0]
			case "r":
				at += m.N[0]
			case "b":
				got = append(got, at)
			}
		}
		for _, p := range line {
			if p.move {
				o.Move([]byte(p.data), handle)
			} else {
				o.Input([]byte(p.data), handle)
			}
		}
		got = append(got, at)
		if lost < 500 || !slices.Equal(got, want) {
			t.Errorf("%s: %d gerakan hilang, posisi di %d klik dan di akhir tidak sama dengan pengirimnya", op, lost, len(want)-1)
		}
	}
}

// Salinan klik dan tombol: yang datang lebih dulu yang jalan, tepat sekali, berurutan, dan tidak mendahului yang sebelumnya.
func TestMoveCopies(t *testing.T) {
	many := `G["x",1,0` + strings.Repeat(`,["nop"]`, 62) + `]`
	for name, c := range map[string]struct {
		in   []string // seperti di TestMoveOrder
		want string
	}{
		"salinannya lebih dulu": {
			[]string{`G["x",1,0,["m",0.5,0,2],["b",0,1]]`, `I["m",0.5,0,2]`, `I["b",0,1]`, `I["b",0,0]`}, `m0.5 b0:1 b0:0`},
		"salinannya terlambat, dua kali": {
			[]string{`I["m",0.5,0,2]`, `I["b",0,1]`, `G["x",1,0,["m",0.5,0,2],["b",0,1]]`, `G["x",1,0,["m",0.5,0,2],["b",0,1]]`}, `m0.5 b0:1`},
		"yang sebelumnya belum sampai: menunggu kiriman berikutnya": {
			[]string{`G["x",2,0,["k","KeyA",0]]`, `G["x",1,0,["k","KeyA",1],["k","KeyA",0]]`, `I["k","KeyA",1]`, `I["k","KeyA",0]`}, `kKeyA:1 kKeyA:0`},
		"sebagian sudah jalan": {
			[]string{`I["k","KeyA",1]`, `G["x",1,0,["k","KeyA",1],["m",0.7,0,3],["b",0,1],["k","KeyA",0]]`}, `kKeyA:1 m0.7 b0:1 kKeyA:0`},
		"klik kedua di posisinya sendiri": {
			[]string{`G["x",1,0,["m",0.5,0,2],["b",0,1],["b",0,0],["m",0.9,0,6],["b",0,1]]`}, `m0.5 b0:1 b0:0 m0.9 b0:1`},
		"posisi klik yang belum gilirannya tidak dijalankan": {
			[]string{`G["x",2,0,["m",0.9,0,6],["b",0,1]]`, `G["m",0.2,0,3,0]`}, `m0.2`},
		"gerakan yang menunggu kliknya ikut dilepas": {
			[]string{`G["m",0.8,0,3,1]`, `G["x",1,0,["m",0.5,0,2],["b",0,1]]`}, `m0.5 b0:1 m0.8`},
		"Ctrl+V tidak mendahului isi clipboard": {
			[]string{`G["x",1,1,["k","ControlLeft",1],["k","KeyV",1]]`, `I["c","teks"]`, `G["x",1,1,["k","ControlLeft",1],["k","KeyV",1]]`,
				`I["k","ControlLeft",1]`, `I["k","KeyV",1]`}, `c kControlLeft:1 kKeyV:1`},
		"ulangan tombol yang terlambat tidak menekannya lagi": {
			[]string{`I["k","KeyA",1]`, `I["k","KeyA",1,1]`, `G["x",2,0,["k","KeyA",0]]`, `I["k","KeyA",1,1]`, `I["k","KeyA",0]`, `I["k","KeyB",1]`,
				`I["k","KeyB",1,1]`}, `kKeyA:1 kKeyA:1+ kKeyA:0 kKeyB:1 kKeyB:1+`},
		"ulangan tombol lewat kanal gerak mouse": {
			[]string{`G["x",2,0,["k","KeyA",1,1]]`, `I["k","KeyA",1]`, `G["x",2,0,["k","KeyA",1,1]]`, `G["x",2,0,["k","KeyA",1,1]]`, `I["k","KeyA",0]`,
				`G["x",2,0,["k","KeyA",1,1]]`}, `kKeyA:1 kKeyA:1+ kKeyA:1+ kKeyA:0`},
		"gerak relatif ikut disalin": {
			[]string{`G["x",1,0,["R",7,0,4],["b",0,1]]`, `I["R",7,0,4]`, `I["b",0,1]`, `G["R",9,0,5,1]`}, `r7 b0:1 r2`},
		"yang rusak atau berlebihan diabaikan": {
			[]string{`G["x"]`, `G["x",1]`, `G["x",1,0]`, `G["x","a",0,["b",0,1]]`, `G["x",1,"a",["b",0,1]]`, `G["x",1,0,5,["b",0,1]]`, `G["x",1,0,["c","teks"],["b",0,1]]`,
				`G["x",1,0,["m",0.5,0],["b",0,1]`, many, `I["b",0,1]`}, `b0:1`},
	} {
		var o MoveOrder
		var got []string
		handle := func(d []byte) {
			switch m, _ := ParseInputMsg(d); {
			case m.Op == "m" || m.Op == "r":
				got = append(got, fmt.Sprint(m.Op, m.N[0]))
			case m.Op == "k":
				got = append(got, fmt.Sprint("k", m.Str, ":", m.N[1], strings.Repeat("+", int(m.N[2]))))
			case m.Op == "b":
				got = append(got, fmt.Sprint("b", m.N[0], ":", m.N[1]))
			default:
				got = append(got, m.Op)
			}
		}
		for _, s := range c.in {
			if s[0] == 'I' {
				o.Input([]byte(s[1:]), handle)
			} else {
				o.Move([]byte(s[1:]), handle)
			}
		}
		if g := strings.Join(got, " "); g != c.want {
			t.Errorf("%s: %q, seharusnya %q", name, g, c.want)
		}
	}
}

// Jalur yang kehilangan seperlima paketnya, dan tiap paket andal yang hilang menahan semua sesudahnya 40 satuan waktu. Pengirimnya mengikuti
// sendIn dan copyIn di web/app.js. Semuanya tetap jalan tepat sekali dan berurutan, klik di posisinya, Ctrl+V sesudah isi clipboard-nya, dan
// tidak ada tombol yang tertinggal; yang 95% dijalankan tanpa menunggu kiriman ulang.
func TestMoveCopiesLossy(t *testing.T) {
	type pkt struct {
		at   int
		move bool
		data string
	}
	type sent struct {
		n    float64
		data string
	}
	rnd := rand.New(rand.NewSource(1))
	var line []pkt
	var want []string
	born := map[string]int{} // kapan tiap pesan dikirim
	free, seq, acts, clips, pos := 0, 0, 0, 0, 0.0
	var copies []sent
	early := func(now int, data string) { // bisa hilang, dan bisa saling mendahului
		if rnd.Intn(5) > 0 {
			line = append(line, pkt{now + 1 + rnd.Intn(6), true, data})
		}
	}
	reliable := func(now int, data string) {
		at := now + 1 + rnd.Intn(3)
		if rnd.Intn(5) == 0 {
			at += 40
		}
		free = max(free, at)
		line = append(line, pkt{free, false, data})
	}
	move := func(now int) string {
		seq++
		pos++
		early(now, fmt.Sprintf(`["m",%v,0,%d,%d]`, pos, seq, acts))
		return fmt.Sprintf(`["m",%v,0,%d]`, pos, seq)
	}
	last := move(0)
	act := func(now int, data string) { // tiap pesan berbeda, supaya yang jalan dua kali ketahuan
		reliable(now, last)
		reliable(now, data)
		acts++
		born[data] = now
		want = append(want, data)
		copies = append(copies, sent{float64(acts), last + "," + data})
		copies = copies[max(0, len(copies)-3):] // tiap salinan membawa beberapa yang terakhir
		out := fmt.Sprintf(`["x",%v,%d`, copies[0].n, clips)
		for _, c := range copies {
			out += "," + c.data
		}
		for _, later := range []int{0, 5, 15, 25} {
			early(now+later, out+"]")
		}
	}
	at := map[string]float64{} // posisi mouse di tiap pesan
	const steps = 3000
	for i := 1; i <= steps; i++ {
		now := i * 20
		last = move(now)
		code := `"Key` + strconv.Itoa(i) + `"`
		switch rnd.Intn(24) {
		case 0, 1, 2, 3, 4, 5, 6, 7, 8, 9:
			at[fmt.Sprintf(`["b",%d,1]`, i)] = pos
			act(now, fmt.Sprintf(`["b",%d,1]`, i))
			act(now+6, fmt.Sprintf(`["b",%d,0]`, i))
		case 10, 11, 12, 13, 14, 15, 16, 17, 18, 19: // ditahan: ulangannya tidak dihitung, lewat kanal andal seperti pengontrol versi lama, atau lewat kanal gerak mouse
			act(now, `["k",`+code+`,1]`)
			for k := range 4 {
				if again := `["k",` + code + `,1,1]`; i%2 == 0 {
					reliable(now+4+k, again)
				} else {
					early(now+4+k, fmt.Sprintf(`["x",%d,%d,%s]`, acts+1, clips, again))
				}
			}
			act(now+9, `["k",`+code+`,0]`)
		case 20:
			reliable(now, `["c","`+strconv.Itoa(i)+`"]`)
			clips++
			copies = nil
			act(now, fmt.Sprintf(`["k","KeyV",1,0,%d]`, i))
			act(now+3, fmt.Sprintf(`["k","KeyV",0,0,%d]`, i))
		}
	}
	slices.SortStableFunc(line, func(a, b pkt) int { return a.at - b.at })

	var o MoveOrder
	var got, wrong []string
	var late []int
	now, here, clip, down := 0, 0.0, "", map[string]bool{}
	handle := func(d []byte) {
		m, _ := ParseInputMsg(d)
		switch {
		case m.Op == "m":
			here = m.N[0]
			return
		case m.Op == "c":
			clip = m.Str
			return
		case isRepeat(m):
			if !down[m.Str] {
				wrong = append(wrong, "ulangan sesudah dilepas "+m.Str)
			}
			return
		case m.Op == "k" && m.Str == "KeyV" && strconv.Itoa(int(m.N[3])) != clip:
			wrong = append(wrong, fmt.Sprintf("Ctrl+V %v menempelkan %s", m.N[3], clip))
		case m.Op == "b" && m.N[1] == 1 && at[string(d)] != here:
			wrong = append(wrong, fmt.Sprintf("klik %s di %v, seharusnya %v", d, here, at[string(d)]))
		}
		if m.Op == "k" {
			down[m.Str] = m.N[1] == 1
		}
		got, late = append(got, string(d)), append(late, now-born[string(d)])
	}
	for _, p := range line {
		if now = p.at; p.move {
			o.Move([]byte(p.data), handle)
		} else {
			o.Input([]byte(p.data), handle)
		}
	}
	for k, d := range down {
		if d {
			wrong = append(wrong, "tertinggal "+k)
		}
	}
	if len(wrong) > 0 || !slices.Equal(got, want) || len(want) < steps || clips < 50 {
		t.Fatalf("%d pesan dari %d, sama %v; %d keliru: %s", len(got), len(want), slices.Equal(got, want), len(wrong), strings.Join(wrong[:min(5, len(wrong))], "; "))
	}
	slices.Sort(late)
	if p := late[len(late)*95/100]; p > 20 { // tanpa salinan 43
		t.Errorf("95%% dijalankan sesudah %d satuan waktu, 98%% %d, paling lama %d", p, late[len(late)*98/100], late[len(late)-1])
	}
}

// Kanalnya sungguh tidak berurutan dan tanpa kirim ulang; tanpa itu gerakan kembali saling menunggu.
func TestMoveInit(t *testing.T) {
	c := MoveInit()
	if c.Ordered == nil || *c.Ordered || c.MaxRetransmits == nil || *c.MaxRetransmits != 0 || c.MaxPacketLifeTime != nil {
		t.Fatalf("kanal gerak mouse: %+v", c)
	}
}
