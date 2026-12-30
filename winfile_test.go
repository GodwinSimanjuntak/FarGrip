package main

import "testing"

func TestFileFacts(t *testing.T) {
	const me, other = "S-1-5-21-1-2-3-1001", "S-1-5-21-1-2-3-1002"
	for _, c := range []struct {
		name   string
		f      fileFacts
		owners []string
		ok     bool
	}{
		{"milik SYSTEM", fileFacts{Links: 1, Owner: sidSystem}, nil, true},
		{"milik Administrators", fileFacts{Links: 1, Owner: sidAdmins}, nil, true},
		{"milik pengguna", fileFacts{Links: 1, Owner: me}, nil, false},
		{"milik pengguna saat ini, di foldernya sendiri", fileFacts{Links: 1, Owner: me}, []string{me}, true},
		{"milik pengguna lain", fileFacts{Links: 1, Owner: other}, []string{me}, false},
		{"pemilik tidak terbaca", fileFacts{Links: 1}, []string{""}, false},
		{"hardlink", fileFacts{Links: 2, Owner: sidSystem}, nil, false},
		{"sudah dihapus", fileFacts{Links: 0, Owner: sidSystem}, nil, false},
		{"folder", fileFacts{Dir: true, Links: 1, Owner: sidSystem}, nil, false},
		{"symlink", fileFacts{Reparse: true, Tag: 0xA000000C, Links: 1, Owner: sidSystem}, nil, false},
		{"junction", fileFacts{Dir: true, Reparse: true, Tag: 0xA0000003, Links: 1, Owner: sidSystem}, nil, false},
		{"berkas awan", fileFacts{Reparse: true, Tag: 0x9000601A, Links: 1, Owner: sidSystem}, nil, false},
	} {
		if err := c.f.distrust(c.owners...); (err == nil) != c.ok {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	for _, c := range []struct {
		name string
		f    fileFacts
		link bool
	}{
		{"biasa", fileFacts{}, false},
		{"junction", fileFacts{Dir: true, Reparse: true, Tag: 0xA0000003}, true},
		{"symlink", fileFacts{Reparse: true, Tag: 0xA000000C}, true},
		{"folder OneDrive", fileFacts{Dir: true, Reparse: true, Tag: 0x9000601A}, false},
		{"tag tanpa atribut", fileFacts{Tag: 0xA0000003}, false},
	} {
		if c.f.link() != c.link {
			t.Errorf("%s: link() = %v", c.name, c.f.link())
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
