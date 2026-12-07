package core

import (
	"bytes"
	"testing"
)

// 红桃视频的海报整文件与固定字节（实测 0x88）异或，需要按魔术字节反推后还原。
func TestNativeDecodeCoverRestoresSingleByteXor(t *testing.T) {
	original := []byte{
		0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01,
		0x01, 0x00, 0x00, 0x01, 0x00, 0x01, 0x00, 0x00, 0xff, 0xdb, 0x00, 0x43,
	}
	for index := 0; index < 40; index++ {
		original = append(original, byte(index*7))
	}
	original = append(original, 0xff, 0xd9)
	encoded := make([]byte, len(original))
	for index, value := range original {
		encoded[index] = value ^ 0x88
	}
	if nativeIsCoverImage(encoded) {
		t.Fatal("encoded payload must not look like an image")
	}
	if got := nativeDecodeCover(encoded); !bytes.Equal(got, original) {
		t.Fatalf("single-byte xor cover was not restored: %x", got[:4])
	}
}

// 非图片数据不能被异或还原误判成图片。
func TestNativeDecodeCoverKeepsNonImagePayload(t *testing.T) {
	junk := make([]byte, 256)
	for index := range junk {
		junk[index] = byte(0x13 + index%251)
	}
	if got := nativeDecodeCover(junk); !bytes.Equal(got, junk) {
		t.Fatal("non-image payload was rewritten")
	}
}

// 有些封面的 EOI 后面跟着换行/填充字节（实测 FF D9 0A），必须照样还原。
func TestNativeDecodeCoverAcceptsTrailingBytesAfterEOI(t *testing.T) {
	original := []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01}
	for index := 0; index < 32; index++ {
		original = append(original, byte(index*11))
	}
	original = append(original, 0xff, 0xd9, 0x0a)
	encoded := make([]byte, len(original))
	for index, value := range original {
		encoded[index] = value ^ 0x88
	}
	if got := nativeDecodeCover(encoded); !bytes.Equal(got, original) {
		t.Fatalf("jpeg with trailing byte after EOI was rejected: %x", got[len(got)-4:])
	}
}
