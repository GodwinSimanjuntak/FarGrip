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
	for _, kv := range strings.Split(sent[1], ", ") {
		name, _, _ := strings.Cut(kv, ":")
		if !slices.ContainsFunc(reflect.VisibleFields(reflect.TypeFor[OverlaySpec]()), func(f reflect.StructField) bool { return f.Tag.Get("json") == name }) {
			t.Errorf("app.js mengirim spec.%s, tapi overlaySpec tidak membacanya", name)
		}
	}
}
