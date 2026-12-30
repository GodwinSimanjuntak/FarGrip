package winapi

import (
	"slices"
)

// AceFacts = satu baris izin.
type AceFacts struct {
	Type, Flags uint8
	Mask        uint32
	SID         string
}

// AclFacts = daftar izin (DACL) yang tersimpan pada satu berkas / folder.
type AclFacts struct {
	Open      bool // tanpa DACL: siapa pun boleh apa pun
	Protected bool // tidak ikut berubah menurut folder induknya
	ACEs      []AceFacts
}

const (
	AclRead        = 0x1200A9 // FILE_GENERIC_READ | FILE_GENERIC_EXECUTE
	AclAdd         = 0x116    // FILE_ADD_FILE | FILE_ADD_SUBDIRECTORY | FILE_WRITE_EA | FILE_WRITE_ATTRIBUTES
	AclFull        = 0x1F01FF // FILE_ALL_ACCESS
	AceAllow       = 0x0      // ACCESS_ALLOWED_ACE_TYPE
	AceDeny        = 0x1      // ACCESS_DENIED_ACE_TYPE
	AceToKids      = 0x3      // OBJECT_INHERIT_ACE | CONTAINER_INHERIT_ACE
	AceInheritOnly = 0x8      // INHERIT_ONLY_ACE: hanya untuk isinya, bukan untuk folder itu sendiri
)

// Others = hak pihak selain SYSTEM / Administrators: self pada berkas / folder itu sendiri, kids pada isi yang dibuat
// di dalamnya nanti.
func (a AclFacts) Others() (self, kids uint32) {
	if a.Open {
		return AclFull, AclFull
	}
	for _, e := range a.ACEs {
		m := FileRights(e.Mask)
		switch {
		case e.Type == AceDeny || e.Type == AceAllow && SidPrivileged(e.SID):
			continue
		case e.Type != AceAllow:
			m = AclFull // jenis lain (mis. bersyarat) tidak diartikan
		}
		if e.Flags&AceInheritOnly == 0 {
			self |= m
		}
		if e.Flags&AceToKids != 0 {
			kids |= m
		}
	}
	return self, kids
}

// Gives: sid mendapat semua hak want pada berkas / folder itu sendiri, dan bila kids juga pada isinya nanti.
func (a AclFacts) Gives(sid string, want uint32, kids bool) bool {
	return slices.ContainsFunc(a.ACEs, func(e AceFacts) bool {
		return e.Type == AceAllow && e.SID == sid && FileRights(e.Mask)&want == want && e.Flags&AceInheritOnly == 0 &&
			(!kids || e.Flags&AceToKids == AceToKids)
	})
}

// Serves: SYSTEM dan Administrators sama-sama boleh apa pun. Larangan untuk siapa pun membatalkannya, karena grup yang
// dilarang bisa memuat mereka juga.
func (a AclFacts) Serves(kids bool) bool {
	return a.Gives(SidSystem, AclFull, kids) && a.Gives(SidAdmins, AclFull, kids) &&
		!slices.ContainsFunc(a.ACEs, func(e AceFacts) bool { return e.Type == AceDeny })
}

// FileRights mengganti hak generik (GENERIC_READ, …) dengan hak berkas yang diwakilinya.
func FileRights(m uint32) uint32 {
	for _, g := range [...]struct{ generic, rights uint32 }{
		{1 << 31, 0x120089}, {1 << 30, 0x120116}, {1 << 29, 0x1200A0}, {1 << 28, AclFull},
	} {
		if m&g.generic != 0 {
			m = m&^g.generic | g.rights
		}
	}
	return m
}
