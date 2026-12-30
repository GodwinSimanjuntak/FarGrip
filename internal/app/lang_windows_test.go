package app

import (
	"os"
	"testing"

	"fargrip/internal/common"
)

// Pesan 'lang' hanya berlaku dari jendela dasbor; pilihannya tersimpan di sebelah berkas tema. Ikon tray belum ada di sini.
func TestLangMessage(t *testing.T) {
	t.Setenv("LocalAppData", t.TempDir())
	t.Cleanup(func() { common.SetUILang("id") })
	a := &App{}
	dash, sess := &Win{a: a}, &Win{a: a, session: true}
	for _, c := range []struct {
		w    *Win
		text string
		want string
	}{{sess, "en", "id"}, {dash, "en", "en"}, {sess, "id", "en"}, {dash, "en", "en"}, {dash, "aneh", "id"}} {
		c.w.onWebMessage(`{"cmd":"lang","text":"` + c.text + `"}`)
		if common.UiLang() != c.want || common.LoadLangPref(langFile()) != c.want {
			t.Fatalf("jendela sesi %v mengirim %q: bahasa %q, tersimpan %q, mau %q", c.w.session, c.text, common.UiLang(), common.LoadLangPref(langFile()), c.want)
		}
		if _, err := os.Stat(langFile()); c.w == dash && err != nil {
			t.Fatal(err)
		}
	}
}

// Bahasa Windows terbaca, jadi pemakai baru mendapat bahasa yang benar (StartLang).
func TestWindowsLang(t *testing.T) {
	l := windowsLang()
	if l == "" {
		t.Fatal("bahasa Windows tidak terbaca")
	}
	t.Logf("%s, jadi FarGrip berbahasa %s", l, common.LangOf(l))
}
