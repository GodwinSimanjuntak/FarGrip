package main

// Perintah daya dari menu perangkat (tanpa membuka sesi video): lock / sleep / restart / shutdown; jenis tidur PC ini; dan apakah Windows
// yang sedang berakhir dimatikan atau dimulai ulang.

import (
	"bytes"
	"encoding/xml"
	"strings"
)

var powerActions = map[string]bool{"lock": true, "sleep": true, "restart": true, "shutdown": true}

// sessionPower = aksi daya yang diterima dari dalam sesi (kanal ctrl), yaitu yang ditawarkan menunya: Pusat Kontrol › Daya PC
// remote. "sleep" tidak ada di sana, karena langsung memutus sesinya sendiri dan sesi lain; dari menu perangkat ia tetap ada.
var sessionPower = map[string]bool{"lock": true, "restart": true, "shutdown": true}

// powerAction memutuskan permintaan daya: aksi yang dijalankan, atau alasan menolaknya.
// lockState = lockScreenState() PC ini ("ok" = layar kuncinya terjangkau dari jauh lewat layanan).
//
// No. 22: tanpa layanan layar kunci, PC yang dikunci tidak bisa dibuka lagi dari jauh. "lock" lalu ditolak dengan
// "no-lockscreen" supaya pengontrol diperingatkan dulu; kalau tetap mau, ia mengirim "lock-anyway".
func powerAction(req, lockState string) (action, deny string) {
	switch {
	case req == "lock-anyway":
		return "lock", ""
	case req == "lock" && lockState != "ok":
		return "", "no-lockscreen"
	case !powerActions[req]:
		return "", "bad-action"
	}
	return req, ""
}

// sysPower = keadaan tidur yang ada di PC ini: sleep = S1 sampai S3, standby = Modern Standby (S0), hiber = ada berkas hibernasi.
type sysPower struct{ sleep, standby, hiber bool }

// parsePowerCaps membaca SYSTEM_POWER_CAPABILITIES (76 byte).
func parsePowerCaps(b []byte) (p sysPower) {
	on := func(i int) bool { return i < len(b) && b[i] != 0 }
	p.sleep = on(3) || on(4) || on(5) // S1, S2, S3
	p.hiber = on(8)
	p.standby = on(20) // AoAc: SetSuspendState gagal di sana
	return p
}

// screenSleep: PC ini hanya bisa tidur dengan mematikan layarnya; Windows lalu masuk Modern Standby sendiri.
func (p sysPower) screenSleep() bool { return p.standby && !p.sleep }

// standbyText = Modern Standby untuk log dan info sistem laporan: "ya", "tidak", atau sebabnya tidak diketahui.
func standbyText(p sysPower, err error) string {
	if err != nil {
		return "tidak diketahui (" + err.Error() + ")"
	}
	return yaTidak(p.standby)
}

// Windows memberi kabar yang sama ke semua program saat dimatikan dan saat dimulai ulang. Bedanya hanya tertulis di catatan yang dibuatnya
// begitu diminta: log System, peristiwa 1074 dari User32. offLogQuery = yang dari sepuluh menit terakhir; perintahnya bisa berjeda.
const offLogQuery = "*[System[Provider[@Name='User32'] and EventID=1074 and TimeCreated[timediff(@SystemTime) <= 600000]]]"

// restartLogged: catatan itu (XML satu peristiwa) menyebut mulai ulang. Isian kelimanya ditulis dalam bahasa Windows: "restart" atau
// "power off", dan dalam bahasa Indonesia "mulai ulang" atau sejenisnya. Yang tidak terbaca dianggap dimatikan.
func restartLogged(b []byte) bool {
	var e struct {
		Data []struct {
			Name string `xml:",attr"`
			V    string `xml:",chardata"`
		} `xml:"EventData>Data"`
	}
	if xml.NewDecoder(bytes.NewReader(bytes.ToValidUTF8(b, []byte("?")))).Decode(&e) != nil {
		return false
	}
	for i, d := range e.Data {
		if d.Name == "param5" || d.Name == "" && i == 4 {
			v := strings.ToLower(d.V)
			return strings.Contains(v, "restart") || strings.Contains(v, "reboot") || strings.Contains(v, "ulang")
		}
	}
	return false
}
