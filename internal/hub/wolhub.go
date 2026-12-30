package hub

// Wake-on-LAN di hub: menyimpan MAC, tanda jaringan, dan tanda tangan tiap mesin akun, lalu memilih penjaga yang ada di
// jaringan mesin tujuan. Hub hanya membandingkan tanda jaringan; isinya tidak bisa dibaca di sini (wol.go).

import (
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/proto"
	"fargrip/internal/wake"
)

// wolHubEvery sedikit lebih lama dari WolEvery: perintah yang sampai di penjaga tidak ditolak karena selisih waktu tempuh.
const wolHubEvery = wake.WolEvery + time.Second

// cleanNets menyaring daftar tanda jaringan dari pendaftaran sebuah host.
func cleanNets(in []string) []string { return cleanTags(in, proto.WakeKeyMax) }

func cleanTags(in []string, most int) (out []string) {
	for _, n := range in {
		if wake.NetTagRe.MatchString(n) && len(out) < most {
			out = append(out, n)
		}
	}
	return out
}

// setWake mencatat tanda jaringan dan tanda tangan MAC mesin id, sesudah TouchDevice. Token yang sudah dicabut (mesin
// itu keluar dari akun selagi mendaftar) tidak meninggalkan MAC-nya di akun.
func (s *AccountStore) setWake(email, id, tag, sig, tok string) {
	if !wake.WolSigRe.MatchString(sig) {
		sig = ""
	}
	s.Mu.Lock()
	defer s.Mu.Unlock()
	_, live := s.Tokens[proto.TokenKey(tok)]
	for i := range s.Devs[email] {
		d := &s.Devs[email][i]
		if d.ID != id {
			continue
		}
		if !live {
			if !d.Ended && clearWake(d) { // Ended: lihat signedOut
				s.save()
			}
		} else if d.Net != tag || d.Sig != sig {
			if d.Net != tag {
				d.Mates = nil // penjaga di jaringan yang lama
			}
			d.Net, d.Sig = tag, sig
			s.save()
		}
	}
}

func clearWake(d *AcctDev) bool {
	had := len(d.Macs) > 0 || d.Net != "" || d.Sig != ""
	d.Macs, d.Net, d.Sig, d.Mates = nil, "", "", nil
	return had
}

// signedOut: mesin id mendaftar tanpa akun, jadi MAC-nya tidak tinggal di akun yang dulu dipakainya. Terjadi bila alamat
// hub-nya diisi di Pengaturan, dan di hub bawaan bila akunnya dicabut dari perangkat lain (Config.StayHub). PC yang
// keluar tidak mendaftar ke hub bawaan; aplikasinya mengulang pesan keluar yang tidak sampai (acctleft.go).
//
// Kecuali yang keluar karena password akun diganti (Ended): PC itu masih milik akun yang sama, jadi MAC-nya tetap tersimpan,
// sama seperti PC yang waktu itu sedang mati (staleTags). Tandanya hilang begitu ada yang masuk akun lagi di sana.
func (s *AccountStore) signedOut(id string) {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	changed := false
	for _, list := range s.Devs {
		for i := range list {
			if list[i].ID == id && !list[i].Ended && clearWake(&list[i]) {
				changed = true
			}
		}
	}
	if changed {
		s.save()
	}
}

// staleTags: password akun berganti, jadi semua PC akan memakai kunci bangun baru. Tanda jaringan dan tanda tangan lama tidak
// akan pernah cocok lagi; MAC-nya tetap disimpan supaya PC yang sedang mati masih bisa dinyalakan. Dipanggil dengan s.mu terkunci.
func (s *AccountStore) staleTags(email string) {
	for i := range s.Devs[email] {
		s.Devs[email][i].Net, s.Devs[email][i].Sig, s.Devs[email][i].Mates = "", "", nil
	}
}

const matesMax = 8 // penjaga yang diingat per PC

// noteMates mencatat siapa saja yang sekarang satu jaringan: hh yang baru mendaftar, dengan PC akun yang sama yang boleh
// dinyalakan. PC itu bisa sedang mati; yang dibandingkan tanda jaringan terakhirnya.
func (h *Hub) noteMates(hh *hubHost) {
	h.Mu.Lock()
	email, on := hh.acct, []*hubHost{}
	for _, x := range h.Hosts {
		if x != hh && x.acct == email {
			on = append(on, x)
		}
	}
	for _, x := range h.guards {
		if x != hh && x.acct == email {
			on = append(on, x)
		}
	}
	h.Mu.Unlock()
	if email == "" {
		return
	}
	s, changed := h.Accts, false
	s.Mu.Lock()
	defer s.Mu.Unlock()
	for i := range s.Devs[email] {
		d := &s.Devs[email][i]
		seen := []*hubHost{hh}
		if d.ID == hh.id {
			seen = on
		}
		for _, x := range seen {
			if len(d.Macs) > 0 && !slices.Contains(d.Mates, x.id) && wake.InNet(d.Net, x.nets) == "same" {
				d.Mates = append([]string{x.id}, d.Mates[:min(len(d.Mates), matesMax-1)]...)
				changed = true
			}
		}
	}
	if changed {
		s.save()
	}
}

// oldMates = penjaga yang sedang menyala dan dulu satu jaringan dengan mesin d, dengan h.mu terkunci. Dipakai bila tidak ada
// yang tandanya cocok: router yang diganti selagi d mati mengganti tanda semua penjaga di sana, tetapi tidak tanda d. Hanya
// dugaan, karena penjaganya bisa juga sudah dibawa ke jaringan lain. self seperti di wakeRelays.
func (h *Hub) oldMates(email, self string, d AcctDev) (out []*hubHost) {
	for _, id := range d.Mates {
		for _, hh := range []*hubHost{h.Hosts[id], h.guards[id]} {
			if hh != nil && hh.acct == email && hh.tok != self && hh.wol == wake.WolRelay {
				out = append(out, hh)
			}
		}
	}
	return out
}

// wakeRelays memilih penjaga untuk mesin d, dengan h.mu terkunci. net:
//   - "same": ada penjaga yang tanda jaringannya sama; hanya merekalah yang dipakai.
//   - "unknown": jaringan d atau PC lain yang online tidak diketahui (versi lama). Seperti dulu, perintah dikirim ke
//     semua PC yang mungkin.
//   - "none": semua PC lain yang online ada di jaringan lain, atau tidak ada yang online.
//
// Penjaga yang bukan PC (Hub.guards) ikut dipilih dengan aturan yang sama, dengan salah satu tanda jaringannya.
//
// self = kunci token peminta: PC itu mengirim paketnya sendiri. can = penjaga versi sekarang itu bisa saja menerima tanda
// tangan perintahnya; false = pasti menolak, jadi tidak dipilih.
func (h *Hub) wakeRelays(email, self string, d AcctDev, can func(*hubHost) bool) (net string, out []*hubHost) {
	var same, maybe []*hubHost
	_, tag, _ := strings.Cut(d.Net, ".")
	sure := tag != "" // semua yang dilihat sejauh ini pasti di jaringan lain
	see := func(id string, hh *hubHost) {
		if hh.acct != email || id == d.ID || hh.tok == self || hh.wol == wake.WolOff {
			return
		}
		in := wake.InNet(d.Net, hh.nets)
		sure = sure && in == "other"
		switch {
		case hh.wol == wake.WolRelay && !can(hh):
		case in == "same":
			same = append(same, hh)
		case in == "":
			maybe = append(maybe, hh)
		}
	}
	for id, hh := range h.Hosts {
		see(id, hh)
	}
	for id, hh := range h.guards {
		see(id, hh)
	}
	switch {
	case len(same) > 0:
		return "same", same
	case !sure:
		return "unknown", maybe
	}
	return "none", nil
}

// phoneRelays = wakeRelays untuk HP, dengan h.mu terkunci. HP tidak bisa menandatangani, jadi satu-satunya tanda tangan
// perintahnya milik PC tujuan: penjaga yang tidak memegang kuncinya pasti menolak. why = wakeNoKey bila karena itu tidak ada
// yang tersisa.
func (h *Hub) phoneRelays(email string, d AcctDev) (net string, out []*hubHost, why string) {
	kid, _, _ := strings.Cut(d.Sig, ".")
	net, out = h.wakeRelays(email, "", d, func(hh *hubHost) bool {
		if slices.Contains(hh.kids(), kid) {
			return true
		}
		why = wakeNoKey
		return false
	})
	if len(out) > 0 {
		why = ""
	}
	return net, out, why
}

// kids = pengenal kunci bangun yang dipegang host ini, supaya PC lain di akunnya tahu ke mana memintanya (wolkey.go).
func (hh *hubHost) kids() (out []string) {
	for _, n := range hh.nets {
		if kid, _, _ := strings.Cut(n, "."); !slices.Contains(out, kid) { // penjaga menyebut kunci yang sama untuk tiap jaringannya
			out = append(out, kid)
		}
	}
	return out
}

// wakeAsk = satu perintah bangun yang menunggu jawaban penjaga: ID -> jawabannya ("" = belum menjawab).
type wakeAsk struct {
	got  map[string]string
	left int
	done chan struct{}
}

const wakeWait = 3 * time.Second // paling lama menunggu jawaban penjaga

func (h *Hub) wakeAnswer(id, sid, what string) {
	h.Mu.Lock()
	defer h.Mu.Unlock()
	a := h.wakes[sid]
	if a == nil {
		return
	}
	if was, asked := a.got[id]; !asked || was != "" {
		return
	}
	if what != "sent" && what != "same" {
		what = "no"
	}
	a.got[id] = what
	if a.left--; a.left == 0 {
		close(a.done)
	}
}

// wakeSend mengirim perintah ke relays dan menunggu jawabannya. sent = penjaga yang memastikan paketnya terkirim, same = salah
// satunya di jaringan PC tujuan, old = jumlah penjaga versi lama, yang menuruti hub tetapi tidak pernah menjawab.
func (h *Hub) wakeSend(relays []*hubHost, m proto.Msg) (sent []string, same bool, old int) {
	sent = []string{}
	a := &wakeAsk{got: map[string]string{}, done: make(chan struct{})}
	m.SID = common.RandHex(12)
	for _, hh := range relays {
		if hh.wol == "" {
			old++
		} else {
			a.got[hh.id] = ""
		}
	}
	a.left = len(a.got)
	wait := a.left > 0
	h.Mu.Lock()
	h.wakes[m.SID] = a
	h.Mu.Unlock()
	for _, hh := range relays {
		go hh.ws.Send(m)
	}
	if wait {
		select {
		case <-a.done:
		case <-time.After(wakeWait):
		}
	}
	h.Mu.Lock()
	defer h.Mu.Unlock()
	delete(h.wakes, m.SID)
	for id, what := range a.got {
		if what == "sent" || what == "same" {
			sent = append(sent, id)
			same = same || what == "same"
		}
	}
	return sent, same, old
}

// wakeVia mengerjakan permintaan bangun yang sudah diperiksa haknya: send false = lewat siapa mesin id milik email bisa
// dinyalakan sekarang (tidak mengirim apa pun), true = kirim. via = penjaga di jawabannya. self = kunci token peminta
// (wakeRelays), kosong = HP (phoneRelays); sig = tanda tangan peminta ("" = tidak ada); delay = detik penjaga menunggu sebelum mengirim.
//
// Perintah berjeda hanya diberikan ke penjaga yang menyebut mengenalnya saat mendaftar: yang lain akan mengirim saat itu
// juga. Pada pemeriksaan, net "same" tanpa relays berarti penjaganya ada tetapi harus diperbarui dulu.
//
// guess = kirim lewat oldMates bila tetap tidak ada yang cocok. Penjaga menolak perintah untuk jaringan lain, jadi tanda jaringan
// d tidak ikut; sig-nya dibuat aplikasi tanpa tanda itu juga (WakeApp.serve). HP tidak bisa menandatangani, jadi tidak bisa.
func (h *Hub) wakeVia(email, self, id, sig string, delay int, send, guess bool) (out wake.WakeHub, via []*hubHost, e *proto.AcctErr) {
	var d AcctDev
	for _, x := range h.Accts.Devices(email) {
		if x.ID == id {
			d = x
		}
	}
	if !wake.WolSigRe.MatchString(sig) {
		sig = ""
	}
	switch {
	case len(d.Macs) == 0:
		return out, nil, &proto.AcctErr{Code: 404, Msg: "PC itu belum mengizinkan dinyalakan dari jauh"}
	case delay < 0 || delay > wake.WolMaxDelay || (send && delay > 0 && sig == "") || (guess && (sig == "" || delay > 0)):
		return out, nil, &proto.AcctErr{Code: 400, Msg: "Data tidak terbaca"}
	}
	now := time.Now()
	h.Mu.Lock()
	var net string
	var relays []*hubHost
	if self == "" {
		net, relays, _ = h.phoneRelays(email, d)
	} else {
		signed := d.Sig != "" || sig != "" || !send // pemeriksaan: aplikasinya bisa menandatangani sendiri nanti
		net, relays = h.wakeRelays(email, self, d, func(*hubHost) bool { return signed })
	}
	var old []*hubHost // dugaan
	if self != "" && net != "same" {
		old = slices.DeleteFunc(h.oldMates(email, self, d), func(hh *hubHost) bool { return slices.Contains(relays, hh) })
	}
	if guess { // yang jaringannya tidak bisa dibandingkan tetap ikut dicoba
		relays = append(relays, old...)
	}
	some := len(relays) > 0
	relays = slices.DeleteFunc(relays, func(hh *hubHost) bool { return hh.delay < delay })
	found := len(relays)
	if send {
		ready := relays[:0]
		for _, hh := range relays {
			at := &hh.WokeAt
			if delay > 0 { // selama menunggu, penjaga itu tetap bisa menjalankan perintah lain
				at = &hh.laterAt
			}
			if at.IsZero() || now.Sub(*at) >= wolHubEvery {
				*at = now
				ready = append(ready, hh)
			}
		}
		relays = ready
	}
	h.Mu.Unlock()
	switch {
	case send && some && found == 0:
		return out, nil, &proto.AcctErr{Code: 409, Msg: "Penjaga yang sedang menyala masih versi lama, jadi belum bisa disuruh menunggu. Perbarui FarGrip di sana dulu."}
	case found > 0 && len(relays) == 0:
		return out, nil, &proto.AcctErr{Code: 429, Msg: "PC lain di akunmu baru saja diminta mengirim sinyal menyala. Coba lagi 10 detik lagi."}
	}
	via, mute := relays, 0
	if send {
		m := proto.Msg{T: "wol", ID: d.ID, Macs: d.Macs, Net: d.Net, Sig: d.Sig, By: sig, Delay: delay}
		if guess {
			m.Net, m.Sig = "", ""
		}
		var same bool
		var ids []string
		if ids, same, mute = h.wakeSend(relays, m); same {
			net = "same"
		}
		via = nil
		for _, hh := range relays {
			if slices.Contains(ids, hh.id) {
				via = append(via, hh)
			}
		}
		log.Printf("[hub] nyalakan %s: jaringan %s, jeda %d detik, %d penjaga mengirim, %d versi lama, dari %d", d.ID, net, delay, len(via), mute, len(relays))
	}
	out = wake.WakeHub{Net: net, Relays: []string{}, Relayed: len(via) + mute, Delay: delay, Macs: d.Macs, Tag: d.Net, Sig: d.Sig}
	list := func(from []*hubHost, to *[]string) {
		for _, hh := range from {
			*to = append(*to, hh.id)
			if hh.guard != "" {
				out.Guards = append(out.Guards, proto.RelayName{ID: hh.id, Name: hh.guard})
			}
		}
	}
	list(via, &out.Relays)
	if !send && delay == 0 {
		list(old, &out.Guess)
	}
	return out, via, nil
}

// serveWake: GET ?id=[&delay=] = lewat siapa mesin itu bisa dinyalakan sekarang (tidak mengirim apa pun); POST {id, sig,
// delay, guess} = kirim. Aplikasi lama hanya mengirim {id} dan membaca relayed serta macs.
func (h *Hub) serveWake(post func(func(http.ResponseWriter, *http.Request, acctIn)) http.HandlerFunc) http.HandlerFunc {
	do := func(w http.ResponseWriter, r *http.Request, id, sig string, delay int, send, guess bool) {
		tok := Bearer(r)
		e := &proto.AcctErr{Code: 401, Msg: "Sesi berakhir, silakan masuk lagi"}
		var out wake.WakeHub
		if email := h.Accts.Who(tok); email != "" {
			out, _, e = h.wakeVia(email, proto.TokenKey(tok), id, sig, delay, send, guess)
		}
		if e != nil {
			w.WriteHeader(e.Code)
			common.WriteJSON(w, map[string]string{"error": e.Msg})
			return
		}
		common.WriteJSON(w, out)
	}
	send := post(func(w http.ResponseWriter, r *http.Request, in acctIn) {
		do(w, r, in.ID, in.Sig, in.Delay, true, in.Guess)
	})
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			q := r.URL.Query()
			delay, _ := strconv.Atoi(q.Get("delay"))
			do(w, r, q.Get("id"), "", delay, false, false)
			return
		}
		send(w, r)
	}
}
