package winapi

import (
	"testing"
)

func TestFileFacts(t *testing.T) {
	const me, other = "S-1-5-21-1-2-3-1001", "S-1-5-21-1-2-3-1002"
	for _, c := range []struct {
		name   string
		f      FileFacts
		owners []string
		ok     bool
	}{
		{"milik SYSTEM", FileFacts{Links: 1, Owner: SidSystem}, nil, true},
		{"milik Administrators", FileFacts{Links: 1, Owner: SidAdmins}, nil, true},
		{"milik pengguna", FileFacts{Links: 1, Owner: me}, nil, false},
		{"milik pengguna saat ini, di foldernya sendiri", FileFacts{Links: 1, Owner: me}, []string{me}, true},
		{"milik pengguna lain", FileFacts{Links: 1, Owner: other}, []string{me}, false},
		{"pemilik tidak terbaca", FileFacts{Links: 1}, []string{""}, false},
		{"hardlink", FileFacts{Links: 2, Owner: SidSystem}, nil, false},
		{"sudah dihapus", FileFacts{Links: 0, Owner: SidSystem}, nil, false},
		{"folder", FileFacts{Dir: true, Links: 1, Owner: SidSystem}, nil, false},
		{"symlink", FileFacts{Reparse: true, Tag: 0xA000000C, Links: 1, Owner: SidSystem}, nil, false},
		{"junction", FileFacts{Dir: true, Reparse: true, Tag: 0xA0000003, Links: 1, Owner: SidSystem}, nil, false},
		{"berkas awan", FileFacts{Reparse: true, Tag: 0x9000601A, Links: 1, Owner: SidSystem}, nil, false},
	} {
		if err := c.f.Distrust(c.owners...); (err == nil) != c.ok {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	for _, c := range []struct {
		name string
		f    FileFacts
		link bool
	}{
		{"biasa", FileFacts{}, false},
		{"junction", FileFacts{Dir: true, Reparse: true, Tag: 0xA0000003}, true},
		{"symlink", FileFacts{Reparse: true, Tag: 0xA000000C}, true},
		{"folder OneDrive", FileFacts{Dir: true, Reparse: true, Tag: 0x9000601A}, false},
		{"tag tanpa atribut", FileFacts{Tag: 0xA0000003}, false},
	} {
		if c.f.Link() != c.link {
			t.Errorf("%s: link() = %v", c.name, c.f.Link())
		}
	}
}

func TestPlainName(t *testing.T) {
	for _, s := range []string{"a", "service.log", "sas-policy-asal.txt", "a b (1).txt", "..x", "x.."} {
		if !plainName(s) {
			t.Errorf("%q ditolak", s)
		}
	}
	for _, s := range []string{"", ".", "..", `a\b`, "a/b", `..\x`, "a:b", ":Zone.Identifier", "C:", "a\x00b"} {
		if plainName(s) {
			t.Errorf("%q diterima", s)
		}
	}
}
