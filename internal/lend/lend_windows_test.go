package lend

import (
	"testing"

	"fargrip/internal/common"
)

func TestCamFilled(t *testing.T) {
	name := "FarGripUjiKamera" + common.RandHex(8)
	if CamFilled(name) {
		t.Fatal("terisi sebelum ada yang mengisi")
	}
	c, err := openCamMem(name)
	if err != nil {
		t.Fatal(err)
	}
	if !CamFilled(name) {
		t.Error("yang sedang diisi tidak ketahuan")
	}
	r := mapReader(t, name)
	r.read()
	c.Close()
	if CamFilled(name) { // program yang menjeda kameranya masih memegang memorinya
		t.Error("yang sudah berhenti diisi masih dianggap terisi")
	}
}
