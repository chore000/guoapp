package core

import (
	"bytes"
	"crypto/md5"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"math/bits"
)

// 红果 App（com.phoenix.read）取流接口的签名算法移植。
// 网关对 /novel/player/multi_video_model/v1/ 校验 x-gorgon / x-helios / x-medusa，
// 缺任意一项都表现为「HTTP 200 + 0 字节响应体」，因此需要完整模拟手机端。

func hgv3LE32(v uint32) []byte {
	out := make([]byte, 4)
	binary.LittleEndian.PutUint32(out, v)
	return out
}

func hgv3BE32(v uint32) []byte {
	out := make([]byte, 4)
	binary.BigEndian.PutUint32(out, v)
	return out
}

func hgv3Rol32(value, count uint32) uint32 { return bits.RotateLeft32(value, int(count&31)) }

func hgv3Ror32(value, count uint32) uint32 { return bits.RotateLeft32(value, -int(count&31)) }

func hgv3Ror64(value, count uint64) uint64 {
	n := count & 63
	return bits.RotateLeft64(value, -int(n))
}

// hgv3XorLoop 对应 JS 的 xorBytes：第二段按取模循环。
func hgv3XorLoop(a, b []byte) []byte {
	if len(b) == 0 {
		return append([]byte(nil), a...)
	}
	out := make([]byte, len(a))
	for i := range a {
		out[i] = a[i] ^ b[i%len(b)]
	}
	return out
}

// hgv3Bxor 对应 JS 的 bxor：截断到较短长度。
func hgv3Bxor(a, b []byte) []byte {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	out := make([]byte, n)
	for i := 0; i < n; i++ {
		out[i] = a[i] ^ b[i]
	}
	return out
}

func hgv3Concat(parts ...[]byte) []byte {
	total := 0
	for _, part := range parts {
		total += len(part)
	}
	out := make([]byte, 0, total)
	for _, part := range parts {
		out = append(out, part...)
	}
	return out
}

func hgv3ReverseBits(value byte) byte {
	var result byte
	for i := 0; i < 8; i++ {
		result = result<<1 | (value>>uint(i))&1
	}
	return result
}

// ---------------------------------------------------------------- protobuf

type hgv3Field struct {
	tag   int
	value any
	typ   string
}

func hgv3Varint(value int64) []byte {
	var out []byte
	n := value
	for n > 127 {
		out = append(out, byte(n&127|128))
		n >>= 7
	}
	return append(out, byte(n))
}

func hgv3Zigzag(value int64) int64 {
	if value < 0 {
		return -value*2 - 1
	}
	return value * 2
}

func hgv3Int64(value any) int64 {
	switch x := value.(type) {
	case int:
		return int64(x)
	case int32:
		return int64(x)
	case int64:
		return x
	case uint32:
		return int64(x)
	case uint64:
		return int64(x)
	case float64:
		return int64(x)
	}
	return 0
}

func hgv3ProtoField(tag int, value any, typ string) []byte {
	if value == nil {
		return nil
	}
	switch typ {
	case "bytes", "string", "message":
		var body []byte
		switch x := value.(type) {
		case []byte:
			body = x
		case string:
			if x == "" {
				return nil
			}
			body = []byte(x)
		default:
			body = []byte(fmt.Sprint(x))
		}
		head := append(hgv3Varint(int64(tag)<<3|2), hgv3Varint(int64(len(body)))...)
		return hgv3Concat(head, body)
	case "float":
		out := make([]byte, 4)
		binary.LittleEndian.PutUint32(out, math.Float32bits(float32(hgv3AnyFloat(value))))
		return hgv3Concat(hgv3Varint(int64(tag)<<3|5), out)
	}
	// 未显式声明类型时按值的实际类型判定：字符串与字节串走 length-delimited。
	switch x := value.(type) {
	case string:
		if x == "" {
			return nil
		}
		body := []byte(x)
		head := append(hgv3Varint(int64(tag)<<3|2), hgv3Varint(int64(len(body)))...)
		return hgv3Concat(head, body)
	case []byte:
		if len(x) == 0 {
			return nil
		}
		head := append(hgv3Varint(int64(tag)<<3|2), hgv3Varint(int64(len(x)))...)
		return hgv3Concat(head, x)
	}
	n := hgv3Int64(value)
	if typ == "sint" {
		n = hgv3Zigzag(n)
	}
	return hgv3Concat(hgv3Varint(int64(tag)<<3), hgv3Varint(n))
}

func hgv3AnyFloat(value any) float64 {
	switch x := value.(type) {
	case float64:
		return x
	case float32:
		return float64(x)
	case int:
		return float64(x)
	case int64:
		return float64(x)
	}
	return 0
}

func hgv3Proto(fields []hgv3Field) []byte {
	var out []byte
	for _, field := range fields {
		out = append(out, hgv3ProtoField(field.tag, field.value, field.typ)...)
	}
	return out
}

// ---------------------------------------------------------------- 哈希

func hgv3GetIV(iv uint32, data []byte) uint32 {
	value := iv
	for i := 0; i < len(data); i++ {
		if i&1 == 0 {
			value = value>>4 ^ value ^ value<<6 ^ uint32(data[i])
		} else {
			value = ^(value>>7 ^ value ^ (uint32(data[i]) | value<<12))
		}
	}
	return value
}

func hgv3SumMD5(data []byte) uint32 {
	check := uint32(0x20220420)
	for i := 0; i < 12 && i < len(data); i++ {
		var temp uint32
		if i&1 == 0 {
			temp = check>>3 ^ check
		} else {
			temp = check>>5 ^ check
		}
		if i&1 == 0 {
			check = uint32(data[i]) ^ (check << 7)
		} else {
			check = uint32(data[i]) | (check << 11)
			check = ^check
		}
		check = check ^ temp
	}
	return (check | 4) ^ 0x1000000
}

func hgv3MD5V3Step(kind int, a, b, c, d, m, shift, constant uint32) uint32 {
	var f uint32
	switch kind {
	case 0:
		f = (b & c) | (^b & d)
	case 1:
		f = (b & d) | (c & ^d)
	case 2:
		f = b ^ c ^ d
	default:
		f = c ^ (b | ^d)
	}
	return b + hgv3Rol32(a+f+m+constant, shift)
}

func hgv3MD5SumV3(message []byte, countV2 uint32, orders []byte, countV1 uint32) []byte {
	sv := make([]uint32, 64)
	for i := range sv {
		sv[i] = hgv3Ror32(hgv3Branch2SV[i], countV1)
	}
	start := [4]uint32{
		hgv3Ror32(0x79e0f2fb, countV2), hgv3Ror32(0xc8b52570, countV2),
		hgv3Ror32(0xebc2f8cd, countV2), hgv3Ror32(0x7c104d93, countV2),
	}
	endCount := (countV2 + 6) & 255
	end := [4]uint32{
		hgv3Ror32(0x19be4866, endCount), hgv3Ror32(0xe85986b4, endCount),
		hgv3Ror32(0xe19b326e, endCount), hgv3Ror32(0x71d1d7d4, endCount),
	}
	var m [16]uint32
	for i := 0; i < 16; i++ {
		m[i] = binary.LittleEndian.Uint32(message[i*4:])
	}
	a, b, c, d := start[0], start[1], start[2], start[3]
	run := func(kind int, shifts [16]uint32, offset int) {
		for i := 0; i < 16; i++ {
			order := int(orders[offset+i])
			switch i & 3 {
			case 0:
				a = hgv3MD5V3Step(kind, a, b, c, d, m[order], shifts[i], sv[offset+i])
			case 1:
				d = hgv3MD5V3Step(kind, d, a, b, c, m[order], shifts[i], sv[offset+i])
			case 2:
				c = hgv3MD5V3Step(kind, c, d, a, b, m[order], shifts[i], sv[offset+i])
			case 3:
				b = hgv3MD5V3Step(kind, b, c, d, a, m[order], shifts[i], sv[offset+i])
			}
		}
	}
	run(0, [16]uint32{7, 12, 17, 22, 7, 12, 17, 22, 7, 12, 17, 22, 7, 12, 17, 22}, 0)
	run(1, [16]uint32{5, 9, 14, 20, 5, 9, 14, 20, 5, 9, 14, 20, 5, 9, 14, 20}, 16)
	run(2, [16]uint32{4, 11, 16, 23, 4, 11, 16, 23, 4, 11, 16, 23, 4, 11, 16, 23}, 32)
	run(3, [16]uint32{6, 10, 15, 21, 6, 10, 15, 21, 6, 10, 15, 21, 6, 10, 15, 21}, 48)

	ret := make([]byte, 16)
	binary.LittleEndian.PutUint32(ret[0:], (start[0]+a)^end[0])
	binary.LittleEndian.PutUint32(ret[4:], (start[1]+b)^end[1])
	binary.LittleEndian.PutUint32(ret[8:], (start[2]+c)^end[2])
	binary.LittleEndian.PutUint32(ret[12:], (start[3]+d)^end[3])
	return hgv3Concat(ret, hgv3LE32(hgv3SumMD5(ret)))
}

func hgv3Branch2F13(iv uint32, querySm3, bodyMd5, tsBytes []byte, khronos uint32) []byte {
	v := (iv & 13) * 86
	ivV0 := int((v>>15)&255 + (v>>8)&255)
	n1 := [5]uint32{0x8980f29b, 0xeb549c7f, 0xb08726db, 0xd40cb5e6, 0xe8f559e4}[ivV0]
	countV1 := (n1 + khronos + 1) & 255
	countV2 := n1 + khronos
	shift := (countV2 + 5) & 7
	seed := []byte{0x84, 0x96, 0x77, 0x9d, 0xd4, 0x15, 0x0b, 0xf8}
	pad := make([]byte, len(seed))
	for i, value := range seed {
		pad[i] = byte((uint32(value)|uint32(value)<<8)>>shift) & 255
	}
	input := hgv3Concat(querySm3, bodyMd5, tsBytes, pad, []byte{0xa0, 0x01, 0x00, 0x00})
	orders := hgv3Branch2Orders[ivV0<<6 : (ivV0+1)<<6]
	return hgv3MD5SumV3(input, countV2, orders, countV1)
}

func hgv3HashF13(querySm3, bodyMd5, tsBytes []byte, khronos uint32) []byte {
	iv := hgv3GetIV(hgv3GetIV(hgv3GetIV(0x20230928, querySm3), bodyMd5), tsBytes)
	low := iv & 15
	ivV0 := int((low * 171) >> 9)
	branch := int(low) - ivV0*3
	if branch == 2 {
		return hgv3Branch2F13(iv, querySm3, bodyMd5, tsBytes, khronos)
	}
	if branch != 0 {
		return hgv3Concat(querySm3[:16], bodyMd5, hgv3LE32(hgv3SumMD5(hgv3Concat(querySm3, bodyMd5))))
	}
	ivV1 := hgv3IVV1List[ivV0]
	countV1 := (ivV1 + khronos + 1) & 255
	countV2 := ivV1 + khronos
	tt := make([]uint32, 64)
	for i := range tt {
		tt[i] = hgv3Ror32(hgv3TT02[i], countV1)
	}
	n0 := (countV2 + 2) & 7
	seed := []byte{0xfa, 0x45, 0x61, 0xd7}
	pad := make([]byte, len(seed))
	for i, value := range seed {
		pad[i] = byte((uint32(value)|uint32(value)<<8)>>n0) & 255
	}
	data := hgv3Concat(querySm3, bodyMd5, tsBytes, pad, []byte{0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x01, 0xa0})
	di := make([]uint32, 0, len(data)/4+112)
	for i := 0; i < len(data); i += 4 {
		di = append(di, binary.BigEndian.Uint32(data[i:]))
	}
	di0 := di[0]
	for i := 0; i < 112; i++ {
		di1 := di[i+1]
		di14 := di[i+14]
		r1 := hgv3Rol32(di1, 14) ^ hgv3Rol32(di1, 25) ^ (di1 >> 3)
		r2 := hgv3Rol32(di14, 13) ^ hgv3Rol32(di14, 15) ^ (di14 >> 10)
		di = append(di, di0+di[i+9]+r1+r2)
		di0 = di1
	}
	init := [8]uint32{hgv3Ror32(0x7aba4fc8, countV2&31), hgv3Ror32(0x67166507, countV2&31),
		hgv3Ror32(0x6403fa00, countV2&31), hgv3Ror32(0x340f512f, countV2&31),
		hgv3Ror32(984304912, countV2&31), hgv3Ror32(3005047866, countV2&31),
		hgv3Ror32(2874125293, countV2&31), hgv3Ror32(2152413264, countV2&31)}
	chosen := hgv3Chosen[ivV0]
	d := make([]uint32, 8)
	copy(d, init[:])
	for i := 0; i < chosen[0]; i++ {
		base := ivV1 + uint32(i)
		n0v := di[base&127]
		n1 := ((d[chosen[3]] ^ d[chosen[4]]) & d[chosen[1]]) ^ d[chosen[3]]
		n2 := hgv3Rol32(d[chosen[1]], 26) ^ hgv3Rol32(d[chosen[1]], 21) ^ hgv3Rol32(d[chosen[1]], 7)
		n4 := n0v + n1 + n2 + tt[base&63] + d[chosen[5]]
		n5 := hgv3Rol32(d[chosen[2]], 30) ^ hgv3Rol32(d[chosen[2]], 19) ^ hgv3Rol32(d[chosen[2]], 10)
		n6 := (d[chosen[2]] & d[chosen[6]]) | ((d[chosen[2]] | d[chosen[6]]) & d[chosen[7]])
		n7 := n5 + n6
		old := d[chosen[9]]
		last := d[7]
		copy(d[1:], d[:7])
		d[0] = last
		d[chosen[10]] = n7 + n4
		d[chosen[8]] = old + n4
	}
	ret := make([]byte, 32)
	for i := 0; i < 8; i++ {
		binary.BigEndian.PutUint32(ret[i*4:], d[i]+init[i])
	}
	folded := hgv3Bxor(ret[:16], ret[16:])
	copy(ret, folded)
	return hgv3Concat(ret[:16], hgv3LE32(hgv3SumMD5(ret[:16])))
}

// ---------------------------------------------------------------- x-gorgon / x-helios

func hgv3RC4Gorgon(data, key []byte) []byte {
	s := make([]int, 256)
	for i := range s {
		s[i] = i
	}
	j := 0
	for i := 0; i < 256; i++ {
		j = (j + s[i] + int(key[i%len(key)])) & 255
		s[i] = s[j]
	}
	i2, j2 := 0, 0
	out := make([]byte, len(data))
	for index, value := range data {
		i2 = (i2 + 1) & 255
		x := s[i2]
		j2 = (j2 + x) & 255
		y := s[j2&255]
		s[i2] = y
		out[index] = value ^ byte(s[(y+y)&255])
	}
	return out
}

func hgv3XGorgon(query, body []byte, timestamp, random uint32) string {
	profile := hongguoSignProfileCurrent()
	queryDigest := md5.Sum(query)
	input := append([]byte(nil), queryDigest[:4]...)
	if len(body) > 0 {
		bodyDigest := md5.Sum(body)
		input = append(input, bodyDigest[:4]...)
	} else {
		input = append(input, 0, 0, 0, 0)
	}
	input = append(input, 0, 0, 0, 0)
	input = append(input, hgv3LE32(profile.SDKCode)...)
	input = append(input, hgv3BE32(timestamp)...)
	key := []byte{0x4a, 0x40, 0x16, byte(random >> 8), 0x47, 0x6c, 0x01, byte(random)}
	out := hgv3RC4Gorgon(input, key)
	for i := range out {
		value := out[i]>>4 | out[i]<<4
		next := out[0]
		if i+1 < len(out) {
			next = out[i+1]
		}
		out[i] = ^(hgv3ReverseBits(next^value) ^ 20)
	}
	head := []byte{0x84, 0x04, byte(random), byte(random >> 8), profile.Flags[0], profile.Flags[1]}
	return hex.EncodeToString(append(head, out...))
}

func hgv3Helios(khronos, random uint32) string {
	profile := hongguoSignProfileCurrent()
	data := append(hgv3LE32(random), []byte(profile.Model)...)
	digest := md5.Sum(data)
	ascii := []byte(hex.EncodeToString(digest[:]))
	var words []uint64
	for i := 0; i < 4; i++ {
		words = append(words, binary.LittleEndian.Uint64(ascii[i*8:]))
	}
	table := []uint64{words[0]}
	b0, b8 := words[0], words[1]
	words = words[2:]
	for i := 0; i < 34; i++ {
		x8 := hgv3Ror64(b8, 8) + b0
		x8 ^= uint64(i)
		words = append(words, x8)
		x8 ^= hgv3Ror64(b0, 61)
		table = append(table, x8)
		b0 = x8
		b8 = words[0]
		words = words[1:]
	}
	text := []byte(fmt.Sprintf("%d-%s-%s", khronos, profile.License, profile.Model))
	size := (len(text) + 1 + 15) / 16 * 16
	pad := bytes.Repeat([]byte{byte(16 - len(text)%16)}, size)
	copy(pad, text)
	var out []byte
	for at := 0; at < len(pad); at += 16 {
		a := binary.LittleEndian.Uint64(pad[at:])
		b := binary.LittleEndian.Uint64(pad[at+8:])
		for i := 0; i < 34; i++ {
			b = table[i] ^ (a + hgv3Ror64(b, 8))
			a = b ^ hgv3Ror64(a, 61)
		}
		block := make([]byte, 16)
		binary.LittleEndian.PutUint64(block, a)
		binary.LittleEndian.PutUint64(block[8:], b)
		out = append(out, block...)
	}
	return base64.StdEncoding.EncodeToString(append(hgv3LE32(random), out...))
}

func hgv3SM3(data []byte) []byte {
	return hgv3SM3Sum(data)
}
