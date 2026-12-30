package power

import (
	"errors"
	"strings"
	"testing"

	"fargrip/internal/wake"
)

func TestPowerAction(t *testing.T) {
	cases := []struct{ req, lock, want, deny string }{
		{"lock", "ok", "lock", ""},
		{"lock", "none", "", "no-lockscreen"},       // layanan belum dipasang: peringatkan dulu
		{"lock", "agent-down", "", "no-lockscreen"}, // terpasang tapi agennya tidak menjawab
		{"lock-anyway", "none", "lock", ""},         // sudah diperingatkan
		{"lock-anyway", "ok", "lock", ""},
		{"restart", "none", "restart", ""}, // aksi lain tidak bergantung pada layar kunci
		{"shutdown", "none", "shutdown", ""},
		{"sleep", "ok", "sleep", ""},
		{"format-c", "ok", "", "bad-action"},
		{"", "ok", "", "bad-action"},
	}
	for _, c := range cases {
		a, d := PowerAction(c.req, c.lock)
		if a != c.want || d != c.deny {
			t.Errorf("powerAction(%q, %q) = (%q, %q), mau (%q, %q)", c.req, c.lock, a, d, c.want, c.deny)
		}
	}
}

// Keadaan tidur dari SYSTEM_POWER_CAPABILITIES: hanya PC tanpa S1 sampai S3 yang ditidurkan dengan mematikan layarnya.
func TestPowerCaps(t *testing.T) {
	caps := func(on ...int) []byte {
		b := make([]byte, 76)
		for _, i := range on {
			b[i] = 1
		}
		return b
	}
	for _, x := range []struct {
		name   string
		b      []byte
		want   wake.SysPower
		screen bool
	}{
		{"desktop S3", caps(5, 6, 7, 8), wake.SysPower{Sleep: true, Hiber: true}, false},
		{"laptop Modern Standby", caps(6, 7, 8, 20), wake.SysPower{Standby: true, Hiber: true}, true},
		{"S3 dan Modern Standby", caps(5, 20), wake.SysPower{Sleep: true, Standby: true}, false},
		{"tanpa Sleep", caps(7), wake.SysPower{}, false},
		{"jawaban kosong", nil, wake.SysPower{}, false},
	} {
		if got := wake.ParsePowerCaps(x.b); got != x.want || got.ScreenSleep() != x.screen {
			t.Errorf("%s: %+v, mematikan layar %v", x.name, got, got.ScreenSleep())
		}
	}
	if a, b, c := StandbyText(wake.SysPower{Standby: true}, nil), StandbyText(wake.SysPower{}, nil), StandbyText(wake.SysPower{}, errors.New("x")); a != "ya" || b != "tidak" || c != "tidak diketahui (x)" {
		t.Errorf("untuk log dan laporan: %q %q %q", a, b, c)
	}
}

// Windows memberi kabar yang sama saat dimatikan dan dimulai ulang; bedanya dibaca dari catatannya. Yang tidak jelas dianggap dimatikan.
func TestRestartLogged(t *testing.T) {
	event := func(data string) string {
		return `<Event xmlns='http://schemas.microsoft.com/win/2004/08/events/event'><System><Provider Name='User32' Guid='{b0aa8734-56f7-41cc-b2f4-de228e98b946}' EventSourceName='User32'/><EventID Qualifiers='32768'>1074</EventID><TimeCreated SystemTime='2026-12-29T17:00:00.0000000Z'/><Computer>PC</Computer></System><EventData>` + data + `</EventData></Event>`
	}
	named := func(kind string) string {
		return event(`<Data Name='param1'>C:\Windows\System32\RuntimeBroker.exe (PC)</Data><Data Name='param2'>PC</Data><Data Name='param3'>Other (Unplanned)</Data><Data Name='param4'>0x0</Data><Data Name='param5'>` + kind + `</Data><Data Name='param6'></Data><Data Name='param7'>PC\restart</Data>`)
	}
	for _, c := range []struct {
		name, xml string
		want      bool
	}{
		{"restart", named("restart"), true},
		{"Restart", named(" Restart "), true},
		{"bahasa Indonesia", named("mulai ulang"), true},
		{"dimatikan", named("power off"), false},
		{"dimatikan, tanpa daya", named("shutdown"), false},
		{"tanpa nama isian", event("<Data>a</Data><Data>PC</Data><Data>x</Data><Data>0x0</Data><Data>restart</Data>"), true},
		{"nama pengguna saja", event("<Data>restart</Data><Data>restart</Data>"), false},
		{"bukan XML", "restart", false},
		{"kosong", "", false},
	} {
		if got := restartLogged([]byte(c.xml)); got != c.want {
			t.Errorf("%s: dimulai ulang %v, harusnya %v", c.name, got, c.want)
		}
	}
	if !strings.Contains(offLogQuery, "EventID=1074") || strings.Contains(offLogQuery, "wevtutil") {
		t.Errorf("pertanyaannya %q", offLogQuery)
	}
}
