package core

import (
	"testing"
)

// protoVarint 读取一个 varint，返回数值与新的偏移。
func protoVarint(data []byte, offset int) (uint64, int, bool) {
	var value uint64
	for shift := uint(0); shift < 64 && offset < len(data); shift += 7 {
		current := data[offset]
		offset++
		value |= uint64(current&0x7F) << shift
		if current < 0x80 {
			return value, offset, true
		}
	}
	return 0, offset, false
}

// protoTopLevelVarint 取顶层某个 varint 字段的值（sint 按 zigzag 解码）。
func protoTopLevelVarint(data []byte, field int) (int64, bool) {
	offset := 0
	for offset < len(data) {
		key, next, ok := protoVarint(data, offset)
		if !ok {
			return 0, false
		}
		offset = next
		number, wire := int(key>>3), key&7
		switch wire {
		case 0:
			value, after, ok := protoVarint(data, offset)
			if !ok {
				return 0, false
			}
			offset = after
			if number == field {
				decoded := int64(value >> 1)
				if value&1 != 0 {
					decoded = ^decoded
				}
				return decoded, true
			}
		case 1:
			offset += 8
		case 2:
			length, after, ok := protoVarint(data, offset)
			if !ok {
				return 0, false
			}
			offset = after + int(length)
		case 5:
			offset += 4
		default:
			return 0, false
		}
	}
	return 0, false
}

// TestHongguoMedusaDeviceStatus 守住 x-medusa 21 号字段（设备状态）。
// 服务端从 2026-11-23 起对非真机取值（模拟器 377、旧签名库 312）的播放请求返回
// HTTP 200 + 空 body，而详情接口照常返回，极易被误判成「通道级风控」。
func TestHongguoMedusaDeviceStatus(t *testing.T) {
	captured := []byte(nil)
	hgv3MedusaPlainCapture = func(message []byte) { captured = message }
	defer func() { hgv3MedusaPlainCapture = nil }()

	hgv3BuildMedusa("https://api5-normal-lf.fqnovel.com/novel/player/multi_video_model/v1/?device_id=1", []byte(`{}`), 1700000000, "3731082099830167", hgv3VersionName)
	if len(captured) == 0 {
		t.Fatal("没有抓到 x-medusa 明文消息")
	}
	if hgv3MedusaDeviceStatus != 369 {
		t.Fatalf("设备状态默认值应为真机 369，实际 %d", hgv3MedusaDeviceStatus)
	}
	status, ok := protoTopLevelVarint(captured, 21)
	if !ok {
		t.Fatal("x-medusa 明文里没有 21 号字段（设备状态）")
	}
	if status != 369 {
		t.Fatalf("设备状态字段应为真机取值 369，实际 %d", status)
	}
}
