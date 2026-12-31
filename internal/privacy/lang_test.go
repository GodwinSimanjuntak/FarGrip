package privacy

import (
	"encoding/json"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"fargrip/internal/testkit"
)

// Bahasa tanggal di layar privasi: nilai yang aneh dari pengontrol berarti Indonesia, dan tidak membuat permintaannya ditolak.
func TestPrivacySpecLanguage(t *testing.T) {
	for more, en := range map[string]bool{
		`,"lang":"en"`: true, `,"off":true,"lang":"en"`: true, `,"lang":"id"`: false, ``: false, `,"lang":""`: false, `,"lang":"EN"`: false,
		`,"lang":"Tekan Alt+F4"`: false, `,"lang":null`: false, `,"lang":1`: false, `,"lang":["en"]`: false, `,"lang":{"en":"en"}`: false,
	} {
		var m struct {
			T    string      `json:"t"`
			On   bool        `json:"on"`
			Spec OverlaySpec `json:"spec"`
		}
		msg := `{"t":"privacy","on":true,"spec":{"bg":"#000000","fg":"#FFFFFF"` + more + `}}`
		if err := json.Unmarshal([]byte(msg), &m); err != nil || m.T != "privacy" || !m.On {
			t.Errorf("%s: %v", msg, err)
			continue
		}
		if s := m.Spec.Norm(); bool(s.EN) != en || !s.Valid() || s.BG != "#000000" {
			t.Errorf("%s: %+v", msg, s)
		}
	}
	// halaman mengirim spec dengan nama kolom yang dibaca di sini, dan bahasanya bahasa halaman itu
	sent := regexp.MustCompile(`spec: \{ ([^}]*) \}`).FindStringSubmatch(testkit.GoSource(t, "web/app.js"))
	if sent == nil || !strings.Contains(sent[1], "lang: bdLang.lang") {
		t.Fatalf("app.js tidak mengirim bahasanya di dalam spec: %q", sent)
	}
	keys := strings.Split(sent[1], ", ")
	for _, m := range regexp.MustCompile(`spec\.(\w+) = `).FindAllStringSubmatch(testkit.GoSource(t, "web/overlay.js"), -1) { // yang digambar di sana
		keys = append(keys, m[1]+":")
	}
	if len(keys) < 17 {
		t.Errorf("isian yang ditemukan hanya %q", keys)
	}
	for _, kv := range keys {
		name, _, _ := strings.Cut(kv, ":")
		if !slices.ContainsFunc(reflect.VisibleFields(reflect.TypeFor[OverlaySpec]()), func(f reflect.StructField) bool {
			tag, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			return tag == name
		}) {
			t.Errorf("app.js mengirim spec.%s, tapi overlaySpec tidak membacanya", name)
		}
	}
}
