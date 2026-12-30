package winapi

// Berkas lewat handle. Setiap operasi di sini bekerja pada handle yang sudah terbuka, atau pada satu nama relatif ke
// handle folder: Windows tidak mengartikan ulang path di antara pemeriksaan dan pemakaian, dan tautan (junction,
// symlink) terbuka sebagai tautannya sendiri, tidak pernah diikuti. Aturannya (siapa yang dipercaya, tautan mana yang
// ditolak) di winfile.go.

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

const ShareAll = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE

// NtErr mengubah NTSTATUS menjadi galat Win32, supaya os.IsExist / os.IsPermission / FsErrText mengenalinya.
func NtErr(err error) error {
	if st, ok := err.(windows.NTStatus); ok {
		return st.Errno()
	}
	return err
}

// OpenDirHandle membuka folder p itu sendiri. Bila p tautan, yang terbuka tautannya (lihat FactsOf), bukan sasarannya.
func OpenDirHandle(p string, access uint32) (windows.Handle, error) {
	name, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return 0, err
	}
	return windows.CreateFile(name, access|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE, ShareAll, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
}

// OpenAt membuka atau membuat name (satu nama, bukan path) langsung di dalam folder dir. disposition = FILE_OPEN,
// FILE_CREATE, FILE_OPEN_IF; options = FILE_NON_DIRECTORY_FILE atau FILE_DIRECTORY_FILE; sd = izin berkas baru (nil =
// warisan folder). Handle-nya sinkron dan tidak diwariskan ke proses anak. Berkas yang ditahan oplock program lain membuat
// panggilan ini menunggu sampai dilepas; dengan FILE_COMPLETE_IF_OPLOCKED di options hasilnya ERROR_OPLOCK_BREAK_IN_PROGRESS.
func OpenAt(dir windows.Handle, name string, access, share, disposition, options uint32, sd *windows.SECURITY_DESCRIPTOR) (windows.Handle, error) {
	if !plainName(name) {
		return 0, windows.ERROR_INVALID_NAME
	}
	return NtOpen(dir, name, access, share, disposition, options|windows.FILE_OPEN_REPARSE_POINT, sd)
}

// NtOpen: tanpa FILE_OPEN_REPARSE_POINT di options, tautan diikuti seperti biasa.
func NtOpen(root windows.Handle, name string, access, share, disposition, options uint32, sd *windows.SECURITY_DESCRIPTOR) (windows.Handle, error) {
	n, err := windows.NewNTUnicodeString(name)
	if err != nil {
		return 0, err
	}
	oa := windows.OBJECT_ATTRIBUTES{RootDirectory: root, ObjectName: n, Attributes: windows.OBJ_CASE_INSENSITIVE, SecurityDescriptor: sd}
	oa.Length = uint32(unsafe.Sizeof(oa))
	var h windows.Handle
	var st windows.IO_STATUS_BLOCK
	if err := windows.NtCreateFile(&h, access|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE, &oa, &st, nil, windows.FILE_ATTRIBUTE_NORMAL, share,
		disposition, options|windows.FILE_SYNCHRONOUS_IO_NONALERT|windows.FILE_OPEN_FOR_BACKUP_INTENT, 0, 0); err != nil {
		if h != 0 { // terbuka, tapi oplocknya belum dilepas: memakai handle ini masih bisa menunggu
			windows.CloseHandle(h)
			return 0, windows.ERROR_OPLOCK_BREAK_IN_PROGRESS
		}
		return 0, NtErr(err)
	}
	return h, nil
}

// WriteStream menulis aliran samping (mis. ":Zone.Identifier") pada berkas yang sedang terbuka di h. Galat berarti
// disknya tidak mengenal aliran (FAT, exFAT, sebagian jaringan).
func WriteStream(h windows.Handle, stream string, body []byte) error {
	s, err := NtOpen(h, stream, windows.FILE_WRITE_DATA, ShareAll, windows.FILE_OVERWRITE_IF, windows.FILE_NON_DIRECTORY_FILE|windows.FILE_OPEN_REPARSE_POINT, nil)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(s)
	var n uint32
	return windows.WriteFile(s, body, &n, nil)
}

// FactsOf membaca keadaan berkas / folder di h. Pemiliknya ikut dibaca bila h dibuka dengan READ_CONTROL.
func FactsOf(h windows.Handle) (FileFacts, error) {
	var fi windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &fi); err != nil {
		return FileFacts{}, err
	}
	f := FileFacts{Dir: fi.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0, Reparse: fi.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0,
		Encrypted: fi.FileAttributes&windows.FILE_ATTRIBUTE_ENCRYPTED != 0, Links: fi.NumberOfLinks, Size: int64(fi.FileSizeHigh)<<32 | int64(fi.FileSizeLow)}
	if f.Reparse {
		var tag struct{ Attrs, Tag uint32 } // FILE_ATTRIBUTE_TAG_INFO
		if err := windows.GetFileInformationByHandleEx(h, windows.FileAttributeTagInfo, (*byte)(unsafe.Pointer(&tag)), uint32(unsafe.Sizeof(tag))); err != nil {
			return f, err
		}
		f.Tag = tag.Tag
	}
	if sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION); err == nil {
		if o, _, err := sd.Owner(); err == nil && o != nil {
			f.Owner = o.String()
		}
	}
	return f, nil
}

// DeleteHandle menghapus berkas / folder kosong / tautan yang terbuka di h (dibuka dengan DELETE); namanya hilang saat
// h ditutup. Yang terhapus pasti berkas yang dibuka itu, apa pun yang sekarang memakai path-nya.
func DeleteHandle(h windows.Handle) error {
	flags := uint32(windows.FILE_DISPOSITION_DELETE | windows.FILE_DISPOSITION_POSIX_SEMANTICS | windows.FILE_DISPOSITION_IGNORE_READONLY_ATTRIBUTE)
	if windows.SetFileInformationByHandle(h, windows.FileDispositionInfoEx, (*byte)(unsafe.Pointer(&flags)), uint32(unsafe.Sizeof(flags))) == nil {
		return nil
	}
	del := byte(1) // disk yang tidak mengenal cara di atas (FAT, jaringan)
	return windows.SetFileInformationByHandle(h, windows.FileDispositionInfo, &del, 1)
}

// RenameHandle memindah berkas / folder / tautan yang terbuka di h (dibuka dengan DELETE) menjadi name di dalam folder
// dir; 0 = folder tempatnya sekarang, yang tidak dibuka lagi. Nama yang sudah ada hanya diganti bila replace, juga bila berkas
// lamanya sedang dibuka program lain.
func RenameHandle(h, dir windows.Handle, name string, replace bool) error {
	if !plainName(name) {
		return windows.ERROR_INVALID_NAME
	}
	u, err := windows.UTF16FromString(name)
	if err != nil {
		return err
	}
	u = u[:len(u)-1] // panjangnya dihitung tanpa nol penutup
	// FILE_RENAME_INFORMATION: ReplaceIfExists (1 byte, lalu ganjal), RootDirectory, FileNameLength, FileName
	type head struct {
		Replace uint32
		Root    windows.Handle
		Len     uint32
	}
	const off = int(unsafe.Offsetof(head{}.Len) + unsafe.Sizeof(head{}.Len))
	size := max(off+len(u)*2, int(unsafe.Sizeof(head{}))) // panjang minimum yang diterima kernel
	buf := make([]uint64, size/8+1)                       // rata 8 byte: head berisi handle
	p := (*head)(unsafe.Pointer(&buf[0]))
	p.Root, p.Len = dir, uint32(len(u)*2)
	copy(unsafe.Slice((*uint16)(unsafe.Add(unsafe.Pointer(&buf[0]), off)), len(u)), u)
	set := func(class uint32) error {
		var st windows.IO_STATUS_BLOCK
		return windows.NtSetInformationFile(h, &st, (*byte)(unsafe.Pointer(&buf[0])), uint32(size), class)
	}
	if replace {
		const fileRenameInformationEx = 65 // sama bentuknya, tapi isian pertamanya bendera
		p.Replace = windows.FILE_RENAME_REPLACE_IF_EXISTS | windows.FILE_RENAME_POSIX_SEMANTICS
		if set(fileRenameInformationEx) == nil {
			return nil
		}
		p.Replace = 1 // disk yang tidak mengenal cara di atas (FAT, jaringan)
	}
	return NtErr(set(windows.FileRenameInformation))
}

// SetHandleDACL mengganti DACL berkas / folder yang terbuka di h (WRITE_DAC) dengan milik sd. Berbeda dengan
// SetSecurityInfo, isinya tidak ikut diubah: tidak ada berkas lain yang dibuka, jadi tidak ada tautan yang terikut.
func SetHandleDACL(h windows.Handle, sd *windows.SECURITY_DESCRIPTOR) error {
	return windows.SetKernelObjectSecurity(h, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, sd)
}

// TokenSID = SID pengguna pemilik token.
func TokenSID(t windows.Token) (string, error) {
	u, err := t.GetTokenUser()
	if err != nil {
		return "", err
	}
	return u.User.Sid.String(), nil
}

// ProcessSID = SID pengguna yang menjalankan proses pid.
func ProcessSID(pid uint32) (string, error) {
	p, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(p)
	var t windows.Token
	if err := windows.OpenProcessToken(p, windows.TOKEN_QUERY, &t); err != nil {
		return "", err
	}
	defer t.Close()
	return TokenSID(t)
}
