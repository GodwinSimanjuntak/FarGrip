package testkit

import (
	"bytes"
)

// OnePicture = aliran FLV dengan satu keyframe.
func OnePicture() []byte {
	tag := func(body ...byte) []byte {
		return append(append([]byte{9, 0, 0, byte(len(body)), 0, 0, 0, 0, 0, 0, 0}, body...), 0, 0, 0, 0)
	}
	b := []byte("FLV\x01\x01\x00\x00\x00\x09\x00\x00\x00\x00")
	b = append(b, tag(0x17, 0, 0, 0, 0, 1, 100, 0, 31, 0xff, 0xe1, 0, 2, 0x67, 1, 1, 0, 2, 0x68, 1)...)
	return append(b, tag(0x17, 1, 0, 0, 0, 0, 0, 0, 2, 0x65, 1)...)
}

// Pictures = satu gambar FLV sebesar size pada ms, dengan kepala alirannya bila key; isinya berakhir dengan mark.
func Pictures(key bool, ms, size int, mark byte) []byte {
	tag := func(body ...byte) []byte {
		return append(append([]byte{9, 0, byte(len(body) >> 8), byte(len(body)), byte(ms >> 16), byte(ms >> 8), byte(ms), 0, 0, 0, 0}, body...), 0, 0, 0, 0)
	}
	nal := append(append([]byte{0, 0, byte(size >> 8), byte(size), 0x41}, bytes.Repeat([]byte{1}, size-2)...), mark)
	if !key {
		return tag(append([]byte{0x27, 1, 0, 0, 0}, nal...)...)
	}
	nal[4] = 0x65
	b := append(OnePicture()[:13], tag(0x17, 0, 0, 0, 0, 1, 100, 0, 31, 0xff, 0xe1, 0, 2, 0x67, 1, 1, 0, 2, 0x68, 1)...)
	return append(b, tag(append([]byte{0x17, 1, 0, 0, 0}, nal...)...)...)
}
