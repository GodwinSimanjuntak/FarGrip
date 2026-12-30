package main

// Lapisan Win32 pipa agen; aturannya di agentpipe.go.

import (
	"fmt"
	"log"
	"os"
	"runtime"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// ---------- agen ----------

// serveAgent melayani pipa agen untuk aplikasi di sesi Windows session; kembali hanya bila gagal.
func serveAgent(session uint32) error {
	// sebelum pipanya ada, supaya tidak ada aplikasi yang melihat agen ini tanpa bisa memeriksanya
	if err := allowAgentQuery(); err != nil {
		log.Printf("aplikasi tidak bisa memastikan agen ini SYSTEM, jadi akan menolaknya: %v", err)
	}
	// O:SY: pemilik pipa ditulis tegas karena itu yang diperiksa aplikasi. Tanpa itu pemiliknya mengikuti token proses,
	// dan token layanan memberi benda barunya pemilik Administrators, bukan SYSTEM.
	return serveAgentPipe(agentPipeMaker(agentPipePath, "O:SY"+agentPipeDACL, session), time.Sleep)
}

// newPipe membuat satu instance pipa name dengan izin sddl; first = hanya bila nama itu belum ada.
func newPipe(name, sddl string, first bool, maxInstances uint32) (windows.Handle, error) {
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return 0, err
	}
	sa := &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	mode := uint32(windows.PIPE_ACCESS_DUPLEX)
	if first {
		mode |= windows.FILE_FLAG_FIRST_PIPE_INSTANCE
	}
	// aliran byte, menunggu, hanya klien di PC ini
	return windows.CreateNamedPipe(utf16(name), mode, windows.PIPE_REJECT_REMOTE_CLIENTS, maxInstances, 1<<20, 1<<16, 0, sa)
}

// agentPipeMaker = pembuat instance pipa agen name dengan izin sddl.
func agentPipeMaker(name, sddl string, session uint32) func(first bool) (pipeInstance, error) {
	return func(first bool) (pipeInstance, error) {
		h, err := newPipe(name, sddl, first, windows.PIPE_UNLIMITED_INSTANCES)
		if err != nil {
			return nil, err
		}
		return agentPipe{h, session}, nil
	}
}

// agentPipe = instance pipa agen untuk klien dari satu sesi Windows.
type agentPipe struct {
	h       windows.Handle
	session uint32
}

func (p agentPipe) wait() error {
	for {
		switch err := windows.ConnectNamedPipe(p.h, nil); err {
		case nil, windows.ERROR_PIPE_CONNECTED:
			return nil
		case windows.ERROR_NO_DATA: // klien sudah pergi lagi sebelum dilayani
			p.reset()
		default:
			return err
		}
	}
}

func (p agentPipe) refuse() string {
	var cs uint32
	if r, _, err := procPipeClientSS.Call(uintptr(p.h), uintptr(unsafe.Pointer(&cs))); r == 0 {
		return fmt.Sprintf("sesi Windows-nya tidak terbaca: %v", err)
	}
	if cs != p.session {
		return fmt.Sprintf("dari sesi %d, bukan %d", cs, p.session)
	}
	return pipeClientTrusted(p.h)
}

func (p agentPipe) reset() { windows.DisconnectNamedPipe(p.h) }

func (p agentPipe) serve() {
	go agentServe(os.NewFile(uintptr(p.h), "agentpipe"), pipeClientSID(p.h))
}

// allowAgentQuery memberi pengguna interaktif hak melihat siapa pemilik proses ini, tidak lebih: aplikasi harus bisa
// memastikan agen ini LocalSystem, padahal proses SYSTEM biasanya tertutup untuknya.
func allowAgentQuery() error {
	iu, err := windows.CreateWellKnownSid(windows.WinInteractiveSid)
	if err != nil {
		return err
	}
	defer runtime.KeepAlive(iu)
	allow := func(h windows.Handle, rights windows.ACCESS_MASK) error {
		sd, err := windows.GetSecurityInfo(h, windows.SE_KERNEL_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			return err
		}
		old, _, err := sd.DACL()
		if err != nil {
			return err
		}
		acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{AccessPermissions: rights, AccessMode: windows.GRANT_ACCESS,
			Trustee: windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeType: windows.TRUSTEE_IS_WELL_KNOWN_GROUP,
				TrusteeValue: windows.TrusteeValueFromSID(iu)}}}, old)
		if err != nil {
			return err
		}
		return windows.SetSecurityInfo(h, windows.SE_KERNEL_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, acl, nil)
	}
	if err := allow(windows.CurrentProcess(), windows.PROCESS_QUERY_LIMITED_INFORMATION); err != nil {
		return fmt.Errorf("izin proses: %w", err)
	}
	var t windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.READ_CONTROL|windows.WRITE_DAC, &t); err != nil {
		return fmt.Errorf("token proses: %w", err)
	}
	defer t.Close()
	if err := allow(windows.Handle(t), windows.TOKEN_QUERY); err != nil {
		return fmt.Errorf("izin token: %w", err)
	}
	return nil
}

// ---------- layanan ----------

// occupyPipe memegang nama pipa name selama proses ini hidup tanpa melayaninya. Satu-satunya instance-nya disambungi
// sendiri: yang mencari server di nama itu mendapat "sibuk", dan program lain tidak bisa membuatnya.
func occupyPipe(name, sddl string) error {
	h, err := newPipe(name, sddl, true, 1)
	if err != nil {
		return err
	}
	if _, err := windows.CreateFile(utf16(name), windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION, 0); err != nil {
		windows.CloseHandle(h)
		return err
	}
	return nil // kedua handle sengaja tidak ditutup
}

// ---------- aplikasi ----------

// agentBusyWait = paling lama menunggu agen yang sedang memeriksa klien lain. Pendek, karena pemanggilnya memegang kunci
// selama menunggu.
const agentBusyWait = 500 * time.Millisecond

// agentDial membuka pipa agen untuk semua peran, dan memastikan servernya agen SYSTEM. Server lain: pipa ditutup tanpa
// satu byte pun dikirim.
func agentDial(wait time.Duration) (*os.File, error) {
	if err := agentGate.blocked(time.Now()); err != nil {
		return nil, err
	}
	h, err := openAgentPipe(wait)
	if err != nil {
		return nil, err
	}
	if err := agentGate.check(pipeServerOf(h), time.Now()); err != nil {
		windows.CloseHandle(h)
		return nil, err
	}
	return os.NewFile(uintptr(h), "agentpipe"), nil
}

// openAgentPipe membuka pipa agen; yang sibuk ditunggu paling lama wait, lalu ERROR_PIPE_BUSY. Server mana pun hanya boleh
// melihat siapa pemanggilnya, bukan bertindak sebagai dia (SECURITY_IDENTIFICATION). OVERLAPPED: tanpa itu tenggat baca dan
// tulis tidak berlaku, dan Close menunggu baca yang tertahan.
func openAgentPipe(wait time.Duration) (windows.Handle, error) {
	name, until := utf16(agentPipePath), time.Now().Add(wait)
	for {
		h, err := windows.CreateFile(name, agentPipeRights, 0, nil, windows.OPEN_EXISTING,
			windows.FILE_FLAG_OVERLAPPED|windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION, 0)
		left := time.Until(until).Milliseconds()
		if err != windows.ERROR_PIPE_BUSY || left <= 0 {
			return h, err
		}
		procWaitPipe.Call(uintptr(unsafe.Pointer(name)), uintptr(left))
	}
}

// pipeServerOf membaca siapa yang melayani pipa h.
func pipeServerOf(h windows.Handle) (s pipeServer) {
	if sd, err := windows.GetSecurityInfo(h, windows.SE_KERNEL_OBJECT, windows.OWNER_SECURITY_INFORMATION); err == nil {
		if o, _, err := sd.Owner(); err == nil && o != nil {
			s.Owner = o.String()
		}
	}
	var pid uint32
	if windows.GetNamedPipeServerProcessId(h, &pid) == nil {
		s.Proc, _ = processSID(pid)
	}
	return s
}
