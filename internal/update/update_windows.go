package update

// Update untuk FarGrip yang terpasang lewat installer (No. 19).
//
// Aplikasi di Program Files tidak bisa menukar exe-nya sendiri (pengguna biasa tidak boleh menulis di sana), dan
// agen SYSTEM hanya melayani exe yang isinya sama persis dengan miliknya. Jadi update dikerjakan agen:
//
//	aplikasi --(pipa, role "update", info rilis dari hub)--> agen SYSTEM
//	agen: cek rilis lebih baru + tanda tangan kunci rilis -> unduh + cek sha256 -> tukar exe di Program Files
//	agen: jalankan "FarGrip.exe service restart" (exe baru) -> layanan & agen mulai lagi dengan exe baru
//	aplikasi: cek sha256 exe di Program Files -> catat versi yang diharapkan -> mulai ulang dari exe baru
//	aplikasi (mulai berikutnya): versinya sungguh berubah, dan agen menerima exe ini -> layar kunci & UAC tetap jalan
//
// Yang tidak terbukti dilaporkan di dasbor dan panel Update (updresult.go), bukan dianggap berhasil.
//
// Agen tidak mempercayai isi permintaan: rilis wajib bertanda tangan kunci rilis yang tertanam di exe-nya sendiri,
// jadi hub yang dibobol (atau program lain) tidak bisa memasang exe palsu yang berjalan sebagai SYSTEM.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"fargrip/internal/agent"
	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/install"
	"fargrip/internal/media"
	"fargrip/internal/release"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

// InstalledCopy: exe ini salinan terpasang di Program Files\FarGrip (lewat installer).
func InstalledCopy() bool {
	exe, err := os.Executable()
	return err == nil && winapi.SamePath(filepath.Dir(exe), config.InstallDir())
}

// InstallExe memasang exe baru di nama exe: fill menulis isinya ke berkas baru di folder yang sama, lalu keduanya ditukar
// (swapExe). Dipakai agen, exe lepas, dan "service install".
func InstallExe(exe string, fill func(f *os.File) error) error {
	// Exe yang ditahan program lain ketahuan sebelum rilisnya diunduh: update otomatis mencobanya lagi tiap beberapa jam.
	if err := install.SwapWithin(time.After(install.SwapWait), func(*atomic.Bool) error { return tryOld(exe) }); errors.Is(err, config.ErrHeld) {
		return err
	}
	// Namanya selalu baru: sisa pemasangan yang terputus bisa sedang ditahan program lain, dan membukanya lagi menunggu program itu.
	f, err := os.CreateTemp(filepath.Dir(exe), "FarGrip.update-*.tmp")
	if err != nil {
		return fmt.Errorf("folder aplikasi tidak bisa ditulisi (%w). Unduh versi baru secara manual", err)
	}
	err = fill(f)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = swapExe(exe, f.Name())
	}
	if err != nil {
		go os.Remove(f.Name()) // di latar: yang menahannya bisa membuatnya menunggu, padahal galatnya sudah diketahui
	}
	return err
}

// FetchRelease mengunduh exe rilis ke f dan memastikan sha256-nya cocok.
func FetchRelease(rel *release.ReleaseInfo, f *os.File, progress func(int)) error {
	resp, err := media.DlClient.Get(rel.URL)
	if err != nil {
		return fmt.Errorf("unduhan gagal: %w. Periksa sambungan internet PC ini, lalu coba lagi", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unduhan gagal (HTTP %d). Coba lagi nanti", resp.StatusCode)
	}
	sum := sha256.New()
	var got int64
	buf := make([]byte, 256<<10)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				return errors.New("berkas update tidak bisa ditulis: " + werr.Error())
			}
			sum.Write(buf[:n])
			got += int64(n)
			if resp.ContentLength > 0 {
				progress(int(got * 100 / resp.ContentLength))
			}
			if got > 300<<20 {
				return errors.New("berkas update terlalu besar")
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return errors.New("unduhan terputus. Periksa sambungan internet PC ini, lalu coba lagi")
		}
	}
	if hex.EncodeToString(sum.Sum(nil)) != rel.SHA256 {
		return errors.New("hash berkas update tidak cocok; update dibatalkan. Coba lagi nanti")
	}
	return nil
}

// openSwap membuka berkas p di folder dir untuk diganti namanya; lock = isinya dikunci juga, supaya tidak ada yang bisa menahannya
// lagi. Yang terus ditahan program lain (RetryHeld) menjadi galat. Exe yang sedang jalan dan ditahan oplock jenis batch tetap
// ditunggu Windows Server 2022 dan 2025, walau OpenNow memintanya tidak menunggu, jadi pemanggilnya membatasi waktunya (SwapWithin).
func openSwap(dir windows.Handle, p string, lock bool) (windows.Handle, error) {
	return install.RetryHeld(func() (windows.Handle, error) {
		h, err := config.OpenNow(dir, filepath.Base(p), windows.FILE_READ_DATA|windows.DELETE, windows.FILE_SHARE_READ|windows.FILE_SHARE_DELETE,
			windows.FILE_OPEN, windows.FILE_NON_DIRECTORY_FILE, nil)
		if err != nil || !lock {
			return h, err
		}
		if err := install.LockExe(h); err != nil {
			windows.CloseHandle(h)
			return 0, err
		}
		return h, nil
	})
}

// tryOld: apakah exe itu bisa diganti sekarang. Isinya tidak dikunci: itu memutus oplock yang mungkin ada padanya, padahal baru
// dicoba.
func tryOld(exe string) error {
	dir, err := config.OpenFolder(filepath.Dir(exe), 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(dir)
	h, err := openSwap(dir, exe, false)
	if err != nil {
		return fmt.Errorf("exe lama tidak bisa diganti: %w", err)
	}
	return windows.CloseHandle(h)
}

// swapExe memasang berkas fresh sebagai exe (putExe), dan menjaganya sampai proses ini berakhir. Yang menjaga exe lama tetap
// memegang berkas lamanya; tanpa penjaga, pengguna lain bisa menahan exe yang baru sampai layanan atau aplikasinya tidak bisa
// dimulai ulang.
func swapExe(exe, fresh string) error {
	return install.SwapWithin(time.After(install.SwapWait), func(taken *atomic.Bool) error {
		_, err := putExe(exe, fresh, taken)
		return err
	})
}

// putExe menaruh berkas fresh di nama exe; keduanya di folder yang sama. Exe yang sedang jalan tidak bisa dihapus, hanya diganti
// namanya, jadi yang lama dipindah ke FarGrip.old-*.exe dan dihapus saat mulai berikutnya. kept = penjaga exe yang baru
// (KeepExe); pemanggil yang menutupnya. taken = lihat SwapWithin.
//
// Pengguna yang boleh membaca folder itu bisa menahan berkas di dalamnya. Karena itu keduanya dibuka dengan hak hapus dan dikunci
// isinya sebelum ada yang berubah, lalu diganti namanya lewat handle itu: yang terus ditahan menggagalkan pemasangan di sini,
// dan selama handle-nya terbuka tidak ada yang bisa menahannya lagi, jadi exe lama selalu bisa dikembalikan.
func putExe(exe, fresh string, taken *atomic.Bool) (kept windows.Handle, err error) {
	dir, err := config.OpenFolder(filepath.Dir(exe), 0)
	if err != nil {
		return 0, fmt.Errorf("folder aplikasi tidak bisa dibuka: %w", err)
	}
	defer windows.CloseHandle(dir)
	local := onLocalDisk(dir)
	rename := func(h windows.Handle) func(string) error {
		return func(name string) error {
			// Nama saja = tetap di foldernya. Folder yang disebut dibuka lagi oleh Windows, dan itu gagal selama pengguna lain
			// membukanya tanpa berbagi. Tidak untuk folder jaringan: protokolnya (SMB) membaca nama dari akar folder yang
			// dibagikan, jadi berkasnya bisa pindah ke sana.
			if local && winapi.RenameHandle(h, 0, name, false) == nil {
				return nil
			}
			return winapi.RenameHandle(h, dir, name, false)
		}
	}
	next, err := openSwap(dir, fresh, true)
	if err != nil {
		return 0, fmt.Errorf("exe baru tidak bisa dipasang: %w", err)
	}
	defer func() {
		if err != nil { // namanya bisa sudah berganti, jadi pemanggil tidak menemukannya lagi
			config.Finish(next, dir, func(h, _ windows.Handle) error { return winapi.DeleteHandle(h) })
			return
		}
		windows.CloseHandle(next)
	}()
	old := func(string) error { return nil } // exe-nya sudah tidak ada: yang baru tinggal menempati namanya
	switch cur, err := openSwap(dir, exe, true); {
	case err == nil:
		defer windows.CloseHandle(cur)
		old = rename(cur)
	case !errors.Is(err, fs.ErrNotExist):
		return 0, fmt.Errorf("exe lama tidak bisa diganti: %w", err)
	}
	if err := install.SwapNames(filepath.Base(exe), fmt.Sprintf("FarGrip.old-%d", time.Now().UnixNano()), old, rename(next), taken); err != nil {
		return 0, err
	}
	return install.KeepExe(exe), nil // selagi next masih memegangnya, jadi tidak ada sela tanpa penjaga
}

// onLocalDisk: folder yang terbuka di h ada di disk PC ini. Folder jaringan, juga yang diberi huruf drive, dan disk yang tidak
// dikenal Mount Manager Windows tidak.
func onLocalDisk(h windows.Handle) bool {
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0x8 /* FILE_NAME_OPENED */)
	return err == nil && int(n) < len(buf) && !strings.HasPrefix(windows.UTF16ToString(buf[:n]), `\\?\UNC\`)
}

// RemoveOldExes menghapus sisa update sebelumnya yang sudah tidak dipakai proses mana pun. Dipanggil di latar: pengguna yang
// boleh membacanya bisa menahannya. Unduhan yang terputus dihapus lebih dulu (di versi lama namanya selalu FarGrip.update.tmp).
func RemoveOldExes(dir string) {
	for _, name := range []string{common.AppName, common.OldAppName} { // sesudah update dari nama lama, sisanya masih memakainya
		os.Remove(filepath.Join(dir, name+".update.tmp"))
		olds, _ := filepath.Glob(filepath.Join(dir, name+".old*.exe"))
		tmps, _ := filepath.Glob(filepath.Join(dir, name+".update-*.tmp"))
		for _, p := range append(tmps, olds...) {
			os.Remove(p)
		}
	}
}

// UpdateViaService (aplikasi): minta agen SYSTEM memasang rilis ini, sambil meneruskan progres unduhannya.
func UpdateViaService(rel *release.ReleaseInfo, progress func(int)) error {
	if err := rel.Verify(true); err != nil {
		return err
	}
	if !agent.AgentUp() {
		return updateRefused(errors.New("update FarGrip yang terpasang dikerjakan layanannya, tapi layanan itu tidak menjawab. Restart PC ini lalu coba lagi, atau jalankan installer versi terbaru"))
	}
	f, err := agent.AgentOpen(agent.AgentHello{Role: "update", Release: rel}, install.AgentBusyWait)
	if err != nil {
		return updateRefused(fmt.Errorf("layanan FarGrip tidak bisa dihubungi: %w. %s", err, install.RetryHint))
	}
	defer f.Close()
	switch err := install.UpdateReplies(f, install.UpdateQuiet, progress); err {
	case nil:
		log.Printf("update %s -> %s dipasang layanan", common.Version, rel.Version)
		return nil
	case install.ErrUpdateCut:
		return updateRefused(err)
	default:
		return err
	}
}

// updateRefused = kenapa agen memutus permintaan update tanpa menjawabnya; err = galat pipanya, bila agen itu mestinya melayani
// aplikasi ini. Dipakai sesudah agennya menolak, bukan untuk melewatinya: agen lama yang exe-nya sudah diganti tapi gagal dimulai
// ulang masih melayani aplikasi ini, dan permintaan yang sama membuatnya mencoba mulai ulang itu lagi (UpdateSlot).
func updateRefused(err error) error {
	switch agent.SecureState(true) {
	case "stale":
		return errors.New("FarGrip dan layanannya di PC ini beda versi. Mulai ulang FarGrip; kalau dasbor masih memintanya, perbarui layanannya")
	case "other-session":
		return errors.New("update hanya bisa dipasang dari FarGrip yang dibuka di layar PC ini, bukan lewat Remote Desktop")
	}
	return err
}

var agentUpd install.UpdateSlot

// AgentUpdate (agen SYSTEM): pasang rilis yang diminta aplikasi di Program Files, lalu mulai ulang layanan.
func AgentUpdate(f *os.File, hello agent.AgentHello) {
	reply := func(v map[string]any) {
		b, _ := json.Marshal(v)
		f.Write(append(b, '\n'))
	}
	fail := func(msg string) {
		log.Printf("update ditolak: %s", msg)
		reply(map[string]any{"error": msg})
	}
	if hello.Release == nil {
		fail("permintaan update kosong")
		return
	}
	rel, err := release.ParseRelease(hello.Release.Spec())
	if err != nil || rel == nil {
		fail("info update tidak valid")
		return
	}
	if !release.NewerVersion(rel.Version, common.Version) {
		fail("versi " + rel.Version + " tidak lebih baru dari " + common.Version)
		return
	}
	if err := rel.Verify(true); err != nil {
		fail(err.Error())
		return
	}
	exe, err := os.Executable()
	if err != nil || !winapi.SamePath(filepath.Dir(exe), config.InstallDir()) {
		fail("layanan tidak berjalan dari Program Files")
		return
	}
	err = agentUpd.Run(rel, func() error {
		log.Printf("memasang update %s -> %s", common.Version, rel.Version)
		last := -1
		return InstallExe(exe, func(f *os.File) error {
			return FetchRelease(rel, f, func(p int) {
				if p/5 != last {
					last = p / 5
					reply(map[string]any{"pct": p})
				}
			})
		})
	}, func() error {
		// menghentikan layanan ikut mematikan agen ini, jadi mulai ulangnya dikerjakan proses terpisah (exe baru)
		cmd := exec.Command(exe, "service", "restart")
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000 /* CREATE_NO_WINDOW */}
		return cmd.Start()
	})
	if err != nil {
		fail(err.Error())
		return
	}
	reply(map[string]any{"ok": true})
}

// ---------- hasil update, diperiksa aplikasi ----------

func UpdateNotePath() string { return filepath.Join(config.AppDataDir(), "update.json") }

// UpdateInstalled memeriksa hasil pemasangan rel (err = galat pemasangnya) sebelum aplikasi menawarkan mulai ulang. Exe yang
// sedang ditahan tidak ditunggu: justru itu yang biasanya menggagalkan pemasangannya, dan galatnya harus sampai ke pengguna.
func UpdateInstalled(rel *release.ReleaseInfo, err error) error {
	exe, _ := os.Executable()
	got, _ := install.ExeOf(exe, -1)
	return install.UpdOutcome.Installed(rel, got, exe, UpdateNotePath(), err)
}

// CheckLastUpdate (saat aplikasi mulai, dengan cara apa pun ia dibuka): apakah update terakhir sungguh jalan. Salinan
// terpasang baru beres bila layanannya juga memakai exe ini.
func CheckLastUpdate() {
	exe, _ := os.Executable()
	note := UpdateNotePath()
	if !install.UpdOutcome.Started(note, exe, common.Version) {
		return
	}
	if !InstalledCopy() {
		os.Remove(note)
		return
	}
	go func() {
		defer common.Guard("hasil update")
		install.ConfirmService(ServiceAccepts, func() { install.UpdOutcome.ServiceLate(common.Version) }, time.Sleep)
		install.UpdOutcome.ServiceReset()
		os.Remove(note)
	}()
}

// ServiceAccepts: agen layanan menerima aplikasi ini, jadi exe dan versinya sama. Agen hanya melayani sesi layar yang
// aktif: dari sesi lain (Remote Desktop, pengguna yang sedang tidak tampil) jawabannya tidak berarti apa-apa.
func ServiceAccepts() (ok, counts bool) {
	if inst, _ := config.SvcState(); !inst {
		return true, true // layanannya sudah dihapus: tidak ada lagi yang harus ikut versi ini
	}
	if !agent.OnConsole() {
		return false, false
	}
	v, err := agent.AgentVersion()
	return err == nil && v == common.Version, true
}
