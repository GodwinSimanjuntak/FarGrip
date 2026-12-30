package host

import (
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fargrip/internal/agent"
	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/desktop"
	"fargrip/internal/install"
	"fargrip/internal/release"
	"fargrip/internal/service"
	"fargrip/internal/testkit"
	"fargrip/internal/update"
	"fargrip/internal/winapi"
)

// signedRelease = rilis yang tanda tangannya sah: selama tes ini kunci rilis build ini diganti kunci uji.
func signedRelease(t *testing.T, v, sha, url string) *release.ReleaseInfo {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	old := release.ReleasePubKey
	release.ReleasePubKey = hex.EncodeToString(pub)
	t.Cleanup(func() { release.ReleasePubKey = old })
	return &release.ReleaseInfo{Version: v, URL: url, SHA256: sha, Sig: hex.EncodeToString(ed25519.Sign(priv, release.ReleaseMsg(v, sha)))}
}

// updateProcess menjalankan exe (salinan exe tes ini) sebagai FarGrip versi running yang mengerjakan what (lihat
// TestUpdateProcess), dengan data aplikasi di folder data. Hasilnya keadaan panel Update, atau jawaban agennya.
func updateProcess(t *testing.T, exe, data, what, running string, rel *release.ReleaseInfo, env ...string) (state struct {
	Error, Failed, Latest string
	Progress              int
	Ready, Busy, OK       bool
}) {
	t.Helper()
	c := exec.Command(exe, "-test.run=^TestUpdateProcess$", "-test.v")
	c.Env = append(append(os.Environ(), "BD_UJI_UPDATE="+what, "BD_UJI_VERSI="+running, "BD_UJI_RILIS="+rel.Spec(), "BD_UJI_KUNCI="+release.ReleasePubKey, "LOCALAPPDATA="+data), env...)
	out, err := c.CombinedOutput()
	if strings.Contains(string(out), "--- SKIP: ") {
		t.Skipf("%s", out)
	}
	_, res, ok := strings.Cut(string(out), "HASIL ")
	if res, _, _ = strings.Cut(res, "\n"); err != nil || !ok || json.Unmarshal([]byte(res), &state) != nil {
		t.Fatalf("%s: %v\n%s", what, err, out)
	}
	return state
}

// serveRelease = rilis 1.5.0 bertanda tangan yang isinya berkas fresh, diumumkan dan diunduh dari hub uji (hubOf).
func serveRelease(t *testing.T, fresh string) (rel *release.ReleaseInfo) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/FarGrip.exe", func(w http.ResponseWriter, r *http.Request) { http.ServeFile(w, r, fresh) })
	mux.HandleFunc("/api/version", func(w http.ResponseWriter, _ *http.Request) { common.WriteJSON(w, map[string]any{"latest": rel}) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return signedRelease(t, "1.5.0", fileSHA256(fresh), srv.URL+"/FarGrip.exe")
}

func hubOf(rel *release.ReleaseInfo) string { return strings.TrimSuffix(rel.URL, "/FarGrip.exe") }

// Exe lepas dari ujung ke ujung: diunduh, ditukar, dicatat, lalu versinya diperiksa tiap kali exe itu dibuka. Dikerjakan
// salinan exe tes ini, karena yang ditukar adalah exe proses itu sendiri.
func TestUpdatePortable(t *testing.T) {
	dir, exe := testkit.CopyForTest(t, "FarGrip.exe")
	fresh := filepath.Join(dir, "rilis.exe")
	b, err := os.ReadFile(exe)
	if err == nil {
		err = os.WriteFile(fresh, append(b, "rilis baru"...), 0o755) // isi yang beda; exe-nya tetap bisa dijalankan
	}
	if err != nil {
		t.Fatal(err)
	}
	rel := serveRelease(t, fresh)
	data := filepath.Join(dir, "data")
	note := filepath.Join(data, common.AppName, "update.json")
	// gagal dipasang, mis. oleh update otomatis: tanpa mengunduhnya dulu, dan cek ke hub yang berhasil sesudah itu tidak menghapus
	// kabarnya
	if s := updateProcess(t, exe, data, "pasang, exe-nya ditahan", "1.4.0", rel); !strings.Contains(s.Failed, "exe lama tidak bisa diganti: "+config.ErrHeld.Error()) ||
		s.Error != s.Failed || s.Latest != "1.5.0" || s.Progress != 0 || s.Ready || s.Busy || common.FileExists(note) {
		t.Errorf("exe-nya ditahan program lain: %+v, catatan %v", s, common.FileExists(note))
	}
	if s := updateProcess(t, exe, data, "pasang", "1.4.0", rel); s.Error+s.Failed != "" || !s.Ready || fileSHA256(exe) != rel.SHA256 {
		t.Fatalf("memasang: %+v", s)
	}
	if !common.FileExists(note) {
		t.Fatal("versi yang diharapkan tidak dicatat, jadi update yang gagal tidak akan ketahuan")
	}
	for i := 0; i < 2; i++ { // rilisnya ternyata berisi versi lama: gagal, tiap kali aplikasinya dibuka
		if s := updateProcess(t, exe, data, "buka", "1.4.0", rel); !strings.Contains(s.Failed, "1.5.0") || !strings.Contains(s.Failed, "1.4.0") || s.Error != s.Failed {
			t.Errorf("versinya tidak berubah, tapi dasbor berkata %q dan panel Update %q", s.Failed, s.Error)
		}
	}
	if s := updateProcess(t, exe, data, "buka", "1.5.0", rel); s.Error+s.Failed != "" || common.FileExists(note) {
		t.Errorf("update berhasil: %q, catatan masih ada: %v", s.Error, common.FileExists(note))
	}
}

// Oplock pada exe aplikasi yang sedang jalan menggagalkan updatenya, tapi tidak menahan kabarnya. Membuka exe itu untuk diganti
// menunggu pemegangnya (openSwap), dan memeriksa hasil pemasangan juga membacanya.
func TestUpdateHeldSelf(t *testing.T) {
	dir, exe := testkit.CopyForTest(t, "FarGrip.exe")
	fresh := filepath.Join(dir, "rilis.exe")
	testkit.CopyTo(t, exe, fresh)
	s := updateProcess(t, exe, filepath.Join(dir, "data"), "pasang, exe-nya ditahan oplock", "1.4.0", serveRelease(t, fresh))
	if !strings.Contains(s.Failed, config.ErrStuck.Error()) || s.Progress != 0 || s.Busy {
		t.Errorf("%+v", s)
	}
	t.Log(s.Failed) // menunjukkan siapa yang berhenti menunggu: OpenNow, atau SwapWithin
}

// Agen SYSTEM menolak rilis yang tanda tangannya salah, yang tidak lebih baru, dan yang isinya bukan yang ditandatangani, dan exe-nya
// tidak berubah. Hanya ketiga pemeriksaan itu yang mencegah exe sembarang dipasang sebagai SYSTEM.
func TestUpdateRefused(t *testing.T) {
	root, self := testkit.CopyForTest(t, "salinan.exe")
	t.Setenv("ProgramFiles", root)
	if err := os.MkdirAll(config.InstallDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	exe, fresh := filepath.Join(config.InstallDir(), "FarGrip.exe"), filepath.Join(root, "rilis.exe")
	testkit.CopyTo(t, self, exe)
	if err := os.WriteFile(fresh, []byte("bukan program"), 0o644); err != nil {
		t.Fatal(err)
	}
	good, was := serveRelease(t, fresh), fileSHA256(exe)
	forged := *good
	forged.Sig = strings.Repeat("1", len(good.Sig))
	refused := func(what, running string, rel *release.ReleaseInfo, want string) {
		t.Helper()
		s := updateProcess(t, exe, filepath.Join(root, "data"), "agen yang menolak", running, rel)
		if s.OK || !strings.Contains(s.Error, want) || fileSHA256(exe) != was {
			t.Errorf("%s: agen menjawab %+v, exe-nya berubah = %v", what, s, fileSHA256(exe) != was)
			testkit.CopyTo(t, self, exe)
		}
	}
	refused("tanda tangan salah", "1.4.0", &forged, "tanda tangan")
	refused("tidak lebih baru", good.Version, good, "tidak lebih baru")
	if err := os.WriteFile(fresh, []byte("diganti di tempat unduhan"), 0o644); err != nil {
		t.Fatal(err)
	}
	refused("isinya bukan yang ditandatangani", "1.4.0", good, "hash berkas update tidak cocok")
}

// Salinan terpasang (Program Files) diperbarui agennya. Agen tidak menjawab berhasil bila layanannya tidak bisa dimulai
// ulang, dan aplikasi yang sudah versi baru tetap mencatat updatenya sampai layanannya menerima exe ini.
func TestUpdateInstalledCopy(t *testing.T) {
	root, self := testkit.CopyForTest(t, "salinan.exe")
	t.Setenv("ProgramFiles", root)
	if err := os.MkdirAll(config.InstallDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(config.InstallDir(), "FarGrip.exe")
	fresh := filepath.Join(root, "rilis.exe")
	if err := os.WriteFile(fresh, []byte("bukan program"), 0o644); err != nil {
		t.Fatal(err)
	}
	rel := serveRelease(t, fresh)
	data := filepath.Join(root, "data")
	updateProcess(t, self, data, "layanan dari exe lepas", "1.4.0", rel, "BD_UJI_TUJUAN="+exe)
	if s := updateProcess(t, exe, data, "agen", "1.4.0", rel); s.OK || !strings.Contains(s.Error, "layanannya tidak bisa dimulai ulang") || fileSHA256(exe) != rel.SHA256 {
		t.Errorf("exe baru terpasang tapi tidak bisa dijalankan, dan agen menjawab %+v", s)
	}

	testkit.Eventually(t, "exe yang bukan program tidak bisa dihapus", func() bool { return os.Remove(exe) == nil }) // diulang: lihat MustHold
	testkit.CopyTo(t, self, exe)
	note := filepath.Join(data, common.AppName, "update.json")
	if err := new(install.UpdateOutcome).Installed(&release.ReleaseInfo{Version: "1.5.0", SHA256: fileSHA256(exe)}, sumOf(exe), exe, note, nil); err != nil {
		t.Fatal(err)
	}
	if s := updateProcess(t, exe, data, "buka sebentar", "1.5.0", rel, "BD_UJI_LAYANAN=EventLog"); s.Error != "" || !common.FileExists(note) {
		t.Errorf("layanannya belum menerima aplikasi ini: %q, catatan masih ada: %v", s.Error, common.FileExists(note))
	}
	for _, what := range []string{"buka", "buka, sudah ditandai"} {
		if err := new(install.UpdateOutcome).Installed(&release.ReleaseInfo{Version: "1.5.0", SHA256: fileSHA256(exe)}, sumOf(exe), exe, note, nil); err != nil {
			t.Fatal(err)
		}
		if s := updateProcess(t, exe, data, what, "1.5.0", rel, "BD_UJI_LAYANAN=fargrip-uji-tidak-ada"); s.Error != "" || common.FileExists(note) {
			t.Errorf("%s: layanannya sudah dihapus: %q, catatan masih ada: %v", what, s.Error, common.FileExists(note))
		}
	}
}

// TestUpdateProcess = proses milik updateProcess. "layanan dari exe lepas" memasang exe ini sebagai exe layanan di BD_UJI_TUJUAN.
// "pasang" memasang rilis lewat jalur tombol Update, selagi program lain sebentar memegang exe ini ("exe-nya ditahan" = terus
// memegangnya); "agen" memasangnya sebagai agen layanan; "buka" mulai seperti aplikasi biasa dan menunggu hasil update terakhir
// diperiksa, "buka sebentar" paling lama sedetik. "buka, sudah ditandai" = layanannya sudah sempat dinyatakan belum ikut versi baru.
func TestUpdateProcess(t *testing.T) {
	what := os.Getenv("BD_UJI_UPDATE")
	if what == "" {
		t.Skip("dijalankan TestUpdatePortable, TestUpdateHeldSelf, TestUpdateInstalledCopy, dan TestUpdateRefused")
	}
	common.Version, release.ReleasePubKey, config.SvcName = os.Getenv("BD_UJI_VERSI"), os.Getenv("BD_UJI_KUNCI"), os.Getenv("BD_UJI_LAYANAN")
	agent.AgentPipePath = testkit.PipePrefixForTest + common.RandHex(8)
	os.Setenv("ProgramFiles", filepath.Dir(winapi.ExeDir())) // exe di folder bernama FarGrip = salinan terpasang
	rel, err := release.ParseRelease(os.Getenv("BD_UJI_RILIS"))
	if err != nil {
		t.Fatal(err)
	}
	h := &Host{Cfg: &config.Config{Hub: hubOf(rel)}}
	exe := filepath.Join(winapi.ExeDir(), "FarGrip.exe")
	guarded := func() { // sampai proses ini berakhir: yang akan menjaganya, layanan atau aplikasi yang dimulai lagi, belum jalan
		if release, err := holdAlone(exe); err == nil {
			release()
			t.Error("exe yang baru dipasang bisa ditahan program lain")
		}
	}
	switch what {
	case "layanan dari exe lepas":
		self, _ := os.Executable()
		exe = os.Getenv("BD_UJI_TUJUAN")
		if err := service.CopyFile(self, exe); err != nil {
			t.Error(err)
		}
		guarded()
	case "agen", "agen yang menolak":
		f, err := os.Create(filepath.Join(t.TempDir(), "jawaban"))
		if err != nil {
			t.Fatal(err)
		}
		update.AgentUpdate(f, agent.AgentHello{Release: rel})
		f.Close()
		if what == "agen" { // yang ditolak: exe-nya tidak diganti, jadi tidak dijaga proses ini
			guarded()
		}
		lines := strings.Split(strings.TrimSpace(testkit.ReadText(t, f.Name())), "\n")
		fmt.Printf("HASIL %s\n", lines[len(lines)-1])
		return
	case "pasang, exe-nya ditahan":
		install.SwapHold = time.Second
		desktop.Upd.Latest = rel
		release := testkit.MustHold(t, exe, holdKeep)
		h.installUpdate()
		release()
		h.refreshUpdate()
	case "pasang, exe-nya ditahan oplock":
		install.SwapWait = 2 * time.Second
		desktop.Upd.Latest = rel
		release := holdOplock(t, exe, false)
		testkit.WhileHeld(t, release, func() { h.installUpdate() })
		release()
	case "pasang":
		install.CheckServiceExe() // seperti saat aplikasi mulai: belum ada layanannya
		desktop.Upd.Latest = rel
		time.AfterFunc(500*time.Millisecond, testkit.MustHold(t, exe, holdKeep)) // mis. antivirus yang memeriksa exe yang baru dijalankan
		h.installUpdate()
		guarded()
		// Layanan yang dipasang sesudah itu memakai exe yang baru, sedangkan proses ini masih versi yang lama.
		os.Setenv("ProgramFiles", winapi.ExeDir())
		if err := os.MkdirAll(config.InstallDir(), 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.CopyTo(t, exe, filepath.Join(config.InstallDir(), "FarGrip.exe"))
		if install.CheckServiceExe(); !install.ServiceStale() {
			t.Error("layanan versi baru dianggap sama dengan aplikasi yang belum dimulai ulang")
		}
	case "buka, sudah ditandai":
		install.UpdOutcome.ServiceLate(common.Version)
		update.CheckLastUpdate()
		for i := 0; i < 100 && common.FileExists(update.UpdateNotePath()); i++ {
			time.Sleep(100 * time.Millisecond)
		}
	default:
		go h.autoUpdateLoop()
		for i := 0; i < map[string]int{"buka": 100, "buka sebentar": 10}[what] && h.updateState()["error"] == "" && common.FileExists(update.UpdateNotePath()); i++ {
			time.Sleep(100 * time.Millisecond)
		}
	}
	b, _ := json.Marshal(h.updateState())
	fmt.Printf("HASIL %s\n", b)
}
