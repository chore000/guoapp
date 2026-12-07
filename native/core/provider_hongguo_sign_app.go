package core

import (
	"crypto/md5"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math/big"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// ---------------------------------------------------------------- AesV3（站点自定义分组密码）

type hgv3Aes struct {
	box   []byte
	con   [4]int
	con2  [4]int
	order [16]int
	init  uint32
	keys  [12][4]byte
}

var hgv3SboxOnce []byte

func hgv3Sbox() []byte {
	if hgv3SboxOnce == nil {
		decoded, err := base64.StdEncoding.DecodeString(hgv3SBoxB64)
		if err == nil {
			hgv3SboxOnce = decoded
		}
	}
	return hgv3SboxOnce
}

func hgv3NewAes(key []byte, khronos uint32) *hgv3Aes {
	box := hgv3Sbox()
	wordSize := int(khronos & 3)
	if len(box) < 1024 {
		wordSize = 0
	}
	a := &hgv3Aes{}
	if len(box) >= 1024 {
		a.box = box[wordSize*256 : (wordSize+1)*256]
	} else {
		a.box = make([]byte, 256)
	}
	cons := [4][4]int{{1, 0, 2, 3}, {1, 3, 0, 2}, {0, 1, 3, 2}, {1, 0, 2, 3}}
	con2s := [4][4]int{{1, 0, 2, 3}, {2, 0, 3, 1}, {0, 1, 3, 2}, {1, 0, 2, 3}}
	orders := [4][16]int{
		{0, 9, 14, 11, 4, 13, 2, 7, 8, 1, 6, 15, 12, 5, 10, 3},
		{0, 9, 14, 15, 4, 13, 2, 7, 8, 1, 6, 3, 12, 5, 10, 11},
		{0, 9, 14, 7, 4, 13, 2, 11, 8, 1, 6, 3, 12, 5, 10, 15},
		{0, 9, 14, 11, 4, 13, 2, 7, 8, 1, 6, 15, 12, 5, 10, 3},
	}
	inits := [4]uint32{0xca025ddc, 0x823dc546, 0xc9420583, 0xc298225f}
	a.con, a.con2, a.order, a.init = cons[wordSize], con2s[wordSize], orders[wordSize], inits[wordSize]

	initial := make([]byte, 16)
	for i := 0; i < 4; i++ {
		binary.LittleEndian.PutUint32(initial[i*4:], a.init)
	}
	mixed := hgv3XorLoop(initial, key)
	expanded := make([]byte, 48)
	copy(expanded, mixed)
	rounds := uint32(8)
	for i := 4; i < 12; i++ {
		at := 4 * (i - 1)
		a0, b0, c0, d0 := expanded[at], expanded[at+1], expanded[at+2], expanded[at+3]
		if i&3 == 0 {
			t := byte((a.init>>(rounds&24) ^ uint32(a.box[b0])) & 255)
			b0, c0, d0, a0 = a.box[c0], a.box[d0], a.box[a0], t
		}
		rounds += 2
		expanded[at+4] = a0 ^ expanded[at-12]
		expanded[at+5] = b0 ^ expanded[at-11]
		expanded[at+6] = c0 ^ expanded[at-10]
		expanded[at+7] = d0 ^ expanded[at-9]
	}
	for i := 0; i < 12; i++ {
		copy(a.keys[i][:], expanded[i*4:i*4+4])
	}
	return a
}

func (a *hgv3Aes) add(rows *[4][4]byte, keys [][4]byte) {
	for i := 0; i < 4; i++ {
		for j := 0; j < 4; j++ {
			rows[i][j] ^= keys[i][j]
		}
	}
}

func (a *hgv3Aes) addCon(rows *[4][4]byte, keys [][4]byte) {
	for i := 0; i < 4; i++ {
		for j := 0; j < 4; j++ {
			rows[i][j] ^= keys[i][a.con2[j]]
		}
	}
}

func (a *hgv3Aes) sub(rows *[4][4]byte) {
	for i := 0; i < 4; i++ {
		for j := 0; j < 4; j++ {
			rows[i][j] = a.box[rows[i][j]]
		}
	}
	old := *rows
	for i := 0; i < 4; i++ {
		rows[i] = old[a.con2[i]]
	}
}

func (a *hgv3Aes) shift(rows *[4][4]byte) {
	var flat [16]byte
	for i := 0; i < 4; i++ {
		copy(flat[i*4:], rows[i][:])
	}
	for i := 0; i < 16; i++ {
		rows[i/4][i%4] = flat[a.order[i]]
	}
}

func (a *hgv3Aes) shiftCon(rows *[4][4]byte) {
	old := *rows
	for i := 0; i < 4; i++ {
		for j := 0; j < 4; j++ {
			rows[i][j] = old[i][a.con2[j]]
		}
	}
}

func hgv3AesMix(rows *[4][4]byte) {
	xt := func(x byte) byte {
		if x&128 != 0 {
			return (x<<1 ^ 0x1b) & 255
		}
		return (x << 1) & 255
	}
	for i := 0; i < 4; i++ {
		t := rows[0][i] ^ rows[1][i] ^ rows[2][i] ^ rows[3][i]
		u := rows[0][i]
		rows[0][i] ^= t ^ xt(rows[0][i]^rows[1][i])
		rows[1][i] ^= t ^ xt(rows[1][i]^rows[2][i])
		rows[2][i] ^= t ^ xt(rows[2][i]^rows[3][i])
		rows[3][i] ^= t ^ xt(rows[3][i]^u)
	}
}

func (a *hgv3Aes) block(value []byte) []byte {
	var rows [4][4]byte
	for i := 0; i < 4; i++ {
		copy(rows[i][:], value[i*4:i*4+4])
	}
	a.addCon(&rows, a.keys[0:4])
	for i := 1; i < 3; i++ {
		a.sub(&rows)
		a.shift(&rows)
		if i == 1 {
			a.shiftCon(&rows)
			hgv3AesMix(&rows)
		}
		a.addCon(&rows, a.keys[i*4:(i+1)*4])
	}
	a.add(&rows, a.keys[4:8])
	out := make([]byte, 16)
	for i := 0; i < 4; i++ {
		copy(out[i*4:], rows[i][:])
	}
	return out
}

func (a *hgv3Aes) encrypt(data, iv []byte) []byte {
	source := append([]byte(nil), data...)
	plaintext := make([]byte, 32)
	for i := 0; i < 31; i++ {
		at := i * 8
		n0 := (source[at] >> 4) & 2
		n1 := n0 | (source[at+1] & 64)
		n2 := n1 | ((source[at+2] >> 2) & 1)
		n3 := n2 | ((source[at+3] << 3) & 128)
		n4 := n3 | ((source[at+4] >> 1) & 4)
		n5 := n4 | ((source[at+5] << 3) & 16)
		n6 := n5 | ((source[at+6] << 5) & 32)
		plaintext[i] = n6 | ((source[at+7] >> 4) & 8)
	}
	plaintext[31] = 1
	var key []byte
	previous := append([]byte(nil), iv...)
	for i := 0; i < len(plaintext); i += 16 {
		value := a.block(hgv3XorLoop(plaintext[i:i+16], previous))
		key = append(key, value...)
		previous = value
	}
	out := append([]byte(nil), source...)
	for i := 0; i < 31; i++ {
		at := i * 8
		k := key[i]
		out[at] &= 0xdf
		out[at] |= (k << 4) & 32
		out[at+1] &= 0xbf
		out[at+1] |= k & 64
		out[at+2] &= 0xfb
		out[at+2] |= (k << 2) & 4
		out[at+3] &= 0xef
		out[at+3] |= (k >> 3) & 16
		out[at+4] &= 0xf7
		out[at+4] |= (k + k) & 8
		out[at+5] &= 0xfd
		out[at+5] |= (k >> 3) & 2
		out[at+6] &= 0xfe
		out[at+6] |= (k >> 5) & 1
		out[at+7] &= 0x7f
		out[at+7] |= (k << 4) & 128
	}
	return append([]byte{key[len(key)-1]}, out...)
}

// ---------------------------------------------------------------- x-medusa

func hgv3Xmxor(data, key []byte) []byte {
	encoded := make([]byte, len(data))
	for i := 0; i < len(data); i++ {
		at := (i * 4) & 28
		d0, d1 := key[at], key[at+1]
		d2 := byte(((data[i]<<4 | data[i]>>4) & 255) + d0)
		d2 = ^d2 ^ d1
		d2 = byte(((d2&255)<<3 | (d2&255)>>5) & 255)
		d2 = byte((uint16(d2) + uint16(d1)) & 255)
		d2 = d2 ^ d0
		encoded[len(data)-i-1] = ^d2
	}
	last := encoded[len(encoded)-1] ^ encoded[len(encoded)-2]
	first := encoded[0]
	encoded[0] = ^last + first
	encoded[1] = (encoded[0] ^ encoded[len(encoded)-1] ^ 254) + encoded[1]
	x := (last - first) ^ (((encoded[1] << 3) | (encoded[1] >> 5)) & 255) ^ 2
	encoded[2] = encoded[2] + x
	for i := 0; i < len(encoded)-4; i++ {
		temp := (((encoded[i+2] << 3) | (encoded[i+2] >> 5)) & 255) ^ encoded[i+1] ^ byte(i+3)
		encoded[i+3] = ^temp + encoded[i+3]
	}
	encoded[len(encoded)-1] ^= encoded[len(encoded)-2]
	sum := 0
	for i := 0; i < len(encoded)-1; i++ {
		sum += int(encoded[i+1])
	}
	encoded[0] = (encoded[0] ^ encoded[1]) + byte(sum&255)
	return encoded
}

func hgv3KeyHash(signKey []byte, random uint32) (hash []byte, seed []byte) {
	input := hgv3Concat(signKey, hgv3LE32(random), signKey)
	hash = hgv3SM3(input)
	d1 := (random >> 16) & 255
	d2 := ((d1 << 11) | (random >> 24)) ^ (d1 >> 5) ^ d1
	d2 = ^d2
	return hash, hgv3LE32(d2)
}

func hgv3DeviceProto(deviceID, versionName string) []byte {
	return hgv3Proto([]hgv3Field{
		{1, 1, "sint"}, {2, 2, "sint"}, {3, "8662", ""}, {4, deviceID, ""},
		{5, "Ai6svO3PyrwDOUSmO6ZcResxu", ""}, {6, "!noperm!", ""},
		{7, -888888, "sint"}, {8, -888888, "sint"}, {9, 3, "sint"}, {10, -888888, "sint"},
		{11, "!notset!", ""}, {12, "Asia/Shanghai,8", ""}, {13, "zh_CN", ""}, {14, 4, "sint"},
		{16, 255.24993896484375, "float"}, {17, 35.58599090576172, "float"},
		{18, 3.467449188232422, "float"}, {19, 3.467449188232422, "float"},
		{20, 255.1754913330078, "float"}, {21, 42.17544174194336, "float"},
		{22, "16", ""}, {23, 41, "sint"}, {24, 36, "sint"},
		{25, 1728388016635, "sint"}, {26, 1728388016635, "sint"},
		{27, 1728388016635, "sint"}, {28, 1728388016637, "sint"}, {29, -1, "sint"},
		{30, "25053RT47C", ""}, {31, "Redmi", ""}, {32, "25053RT47C", ""},
		{33, "25053RT47C", ""}, {34, "Xiaomi", ""}, {35, "Redmi", ""}, {36, "Redmi", ""},
		{38, 31, "sint"},
	})
}

// hgv3MedusaDeviceStatus 是 x-medusa 顶层 21 号字段（设备状态）。
// 真机上报 369，模拟器上报 377；服务端从 2026-11-23 起对非真机取值直接回空包
// （详情照常返回，只有播放/下载接口空，换设备身份、换域名、加减签名头都无效）。
// 旧抓包这里是 312（v04.06.04 签名库时代），正是本轮长时间空包的真正原因。
// 取值由签名档位统一提供，可用 ZGJ_HONGGUO_DEVICE_STATUS 覆盖。
var hgv3MedusaDeviceStatus = hongguoSignProfileCurrent().DeviceStatus

// hgv3MedusaPlainCapture 仅供测试：抓取最近一次生成的明文消息（加密前）。
var hgv3MedusaPlainCapture func([]byte)

func hgv3BuildMedusa(rawURL string, body []byte, khronos uint32, deviceID, versionName string) string {
	profile := hongguoSignProfileCurrent()
	bodyMd5 := make([]byte, 16)
	if len(body) > 0 {
		sum := md5.Sum(body)
		copy(bodyMd5, sum[:])
	}
	query := rawURL
	if index := strings.Index(rawURL, "?"); index >= 0 {
		query = rawURL[index+1:]
	}
	querySm3 := hgv3SM3([]byte(query))
	ts := hgv3LE32(khronos)
	queryBodyTs := hgv3HashF13(querySm3, bodyMd5, ts, khronos)
	nested := hgv3Proto([]hgv3Field{{1, 111, "sint"}, {2, 10, "sint"}, {3, 694367, "sint"}, {5, 586952199, "sint"}})

	messageRand := int64(hgv3RandInt(1 << 32))
	envLaunch := 100 + int(hgv3RandInt(21))
	envPid := 10001 + int(hgv3RandInt(2000))
	env := hgv3Proto([]hgv3Field{
		{1, envLaunch, "sint"}, {2, 146331399, "sint"}, {3, 146331396, "sint"}, {5, 7, "sint"},
		{6, profile.EnvVersion, ""}, {7, envPid, "sint"},
		{12, hgv3DeviceProto(deviceID, versionName), "message"},
		{13, hgv3Proto([]hgv3Field{{1, hgv3NowFunc().Unix(), "sint"}, {2, -2, "sint"}, {4, 200, "sint"}}), "message"},
		{14, versionName, ""},
	})
	queryHash := hgv3SM3(hgv3Concat([]byte(query), bodyMd5, []byte("none")))
	message := hgv3Proto([]hgv3Field{
		{1, mustHex("f7e85ffad7d7dc3bd62ac87057cf6118"), "bytes"},
		{2, 3, "sint"},
		{3, messageRand, "sint"},
		{4, profile.Model, ""},
		{5, deviceID, ""},
		{6, profile.License, ""},
		{7, versionName, ""},
		{8, profile.MessageVersion, ""},
		{9, int64(profile.SDKCode), "sint"},
		{10, profile.flagsBytes(), "bytes"},
		{12, khronos, "sint"},
		{13, queryBodyTs, "bytes"},
		{14, querySm3[:6], "bytes"},
		{15, nested, "message"},
		{16, "AXYQOS6n2m60x1fVZHIrH3iol", ""},
		{17, khronos, "sint"},
		{19, queryHash, "bytes"},
		{20, "none", ""},
		{21, hgv3MedusaDeviceStatus, "sint"},
		{23, env, "message"},
		{24, `{"cmr":16777216,"cmr2":16777216,"un_h":1879194040,"vpn":0,"kd":0,"fkd":3672518972,"pd":-1872573247,"dyn":"","do":0,"tk":true}`, ""},
	})

	hgv3Trace("message", message)
	if hgv3MedusaPlainCapture != nil {
		hgv3MedusaPlainCapture(append([]byte(nil), message...))
	}
	random := uint32(hgv3RandInt(1 << 32))
	hash, seed := hgv3KeyHash(mustHex(profile.KeyHash), random)
	transformed := hgv3Xmxor(message, hash)
	transformed = hgv3Concat(profile.flagsBytes(), transformed)
	for i, j := 0, len(transformed)-1; i < j; i, j = i+1, j-1 {
		transformed[i], transformed[j] = transformed[j], transformed[i]
	}
	for i := range transformed {
		transformed[i] ^= seed[(^i)&3]
	}
	hgv3Trace("transformed", transformed)
	check := (uint32(querySm3[0])&63)<<14 | 0x18000001 | (uint32(queryBodyTs[0])&63)<<8
	xmRand := uint32(hgv3RandInt(1 << 32))
	packed := hgv3Concat([]byte{0x35}, hgv3LE32(xmRand), hgv3LE32(check), transformed,
		[]byte{byte(random >> 16), byte(random >> 24)})
	hgv3Trace("packed", packed)
	hgv3Trace("hash", hash)
	hgv3Trace("seed", seed)
	encrypted := hgv3NewAes(mustHex("f1593376766ea98d34f31b057a9d5be4"), khronos).
		encrypt(packed, mustHex("1fe109a4125283f418de9e051a969e12"))
	version := mustHex(profile.VersionBlob)
	prefix := make([]byte, 20)
	for i := 0; i < 20; i += 4 {
		binary.LittleEndian.PutUint32(prefix[i:], binary.LittleEndian.Uint32(version[i:])^khronos)
	}
	return base64.StdEncoding.EncodeToString(hgv3Concat(prefix, []byte{byte(random), byte(random >> 8), 0, 1}, encrypted))
}

func hgv3BranchOf(rawURL string, body []byte, khronos uint32) int {
	bodyMd5 := make([]byte, 16)
	if len(body) > 0 {
		sum := md5.Sum(body)
		copy(bodyMd5, sum[:])
	}
	query := rawURL
	if index := strings.Index(rawURL, "?"); index >= 0 {
		query = rawURL[index+1:]
	}
	iv := hgv3GetIV(hgv3GetIV(hgv3GetIV(0x20230928, hgv3SM3([]byte(query))), bodyMd5), hgv3LE32(khronos))
	low := int(iv & 15)
	return low - ((low*171)>>9)*3
}

func mustHex(value string) []byte {
	decoded, err := hex.DecodeString(value)
	if err != nil {
		return nil
	}
	return decoded
}

var hgv3RandIntHook func(max int) int

var hgv3DebugHook func(stage string, data []byte)

var hgv3NowFunc = time.Now

func hgv3Trace(stage string, data []byte) {
	if hgv3DebugHook != nil {
		hgv3DebugHook(stage, data)
	}
}

func hgv3RandInt(max int) int {
	if hgv3RandIntHook != nil {
		return hgv3RandIntHook(max)
	}
	if max <= 0 {
		return 0
	}
	value, err := rand.Int(rand.Reader, big.NewInt(int64(max)))
	if err != nil {
		return int(time.Now().UnixNano()) % max
	}
	return int(value.Int64())
}

// ---------------------------------------------------------------- 设备与请求头

// hgv3NewDevice 生成一对新的设备标识。站点对 device_id 有会话记忆，
// 复用旧值会被判为「未知异常（110001）」，因此每次安装必须新生成；
// iid 与 device_id 固定相差 4096。
func hgv3NewDevice() (deviceID, installID string) {
	base := "19" + fmt.Sprintf("%017d", hgv3RandInt64(1e17))
	value, err := strconv.ParseUint(base, 10, 64)
	if err != nil {
		return base, base
	}
	return base, strconv.FormatUint(value+4096, 10)
}

func hgv3RandInt64(max int64) int64 {
	value, err := rand.Int(rand.Reader, big.NewInt(max))
	if err != nil {
		return time.Now().UnixNano() % max
	}
	return value.Int64()
}

// 版本号取自红线真机（com.phoenix.read 7.4.3.32 / versionCode 74332）。
// 老版本的 version_code 与 UA 会被网关单独加权，务必跟着 App 走。
// 版本号跟随真机。站方会在版本维度做灰度，必要时可用环境变量 ZGJ_HONGGUO_VERSION
// （"7.4.5.32" 或 "74532"）覆盖做单变量对照，不必重新打包。
var (
	hgv3VersionCode = "74332"
	hgv3VersionName = "7.4.3.32"
	hgv3UserAgent   = hgv3UserAgentFor(hgv3VersionCode)
)

const hgv3UserAgentSuffix = " (Linux; U; Android 16; zh_CN; 25053RT47C; Build/BP2A.250605.031.A3; Cronet/TTNetVersion:04657795 2026-01-23 QuicVersion:c67e9834 2025-09-08)"

func hgv3UserAgentFor(code string) string {
	return "com.phoenix.read/" + code + hgv3UserAgentSuffix
}

// parseHongguoVersion 接受 "7.4.5.32" 或 "74532"，返回 code 与点分名。
func parseHongguoVersion(raw string) (string, string) {
	raw = strings.TrimSpace(raw)
	if strings.Contains(raw, ".") {
		code := strings.ReplaceAll(raw, ".", "")
		if len(code) >= 4 && len(code) <= 6 {
			return code, raw
		}
		return "", ""
	}
	if len(raw) < 4 || len(raw) > 6 {
		return "", ""
	}
	name := raw[0:1] + "." + raw[1:2] + "." + raw[2:3] + "." + raw[3:]
	return raw, name
}

func init() {
	if code, name := parseHongguoVersion(os.Getenv("ZGJ_HONGGUO_VERSION")); code != "" {
		hgv3VersionCode, hgv3VersionName = code, name
		hgv3UserAgent = hgv3UserAgentFor(code)
	}
}

func hgv3EncodeComponent(value string) string {
	escaped := url.QueryEscape(value)
	escaped = strings.ReplaceAll(escaped, "+", "%20")
	for _, pair := range [][2]string{{"!", "%21"}, {"'", "%27"}, {"(", "%28"}, {")", "%29"}} {
		escaped = strings.ReplaceAll(escaped, pair[0], pair[1])
	}
	// encodeURIComponent 不转义 *，而 url.QueryEscape 会，需要还原。
	escaped = strings.ReplaceAll(escaped, "%2A", "*")
	return escaped
}

func hgv3EncodeQuery(pairs [][2]string) string {
	parts := make([]string, 0, len(pairs))
	for _, pair := range pairs {
		parts = append(parts, hgv3EncodeComponent(pair[0])+"="+hgv3EncodeComponent(pair[1]))
	}
	return strings.Join(parts, "&")
}

func hgv3DeviceQueryPairs(deviceID, installID string, khronos, ticket int64) [][2]string {
	return [][2]string{
		{"iid", installID}, {"device_id", deviceID}, {"ac", "wifi"}, {"channel", "update_64"},
		{"aid", "8662"}, {"app_name", "novelread"}, {"version_code", hgv3VersionCode},
		{"version_name", hgv3VersionName}, {"device_platform", "android"}, {"os", "android"},
		{"ssmix", "a"}, {"device_type", "25053RT47C"}, {"device_brand", "Redmi"}, {"language", "zh"},
		{"os_api", "36"}, {"os_version", "16"}, {"manifest_version_code", hgv3VersionCode},
		{"resolution", "1280*2772"}, {"dpi", "520"}, {"update_version_code", hgv3VersionCode},
		{"host_abi", "arm64-v8a"}, {"dragon_device_type", "phone"}, {"pv_player", hgv3VersionCode},
		{"compliance_status", "0"}, {"need_personal_recommend", "1"}, {"player_so_load", "1"},
		{"is_android_pad_screen", "0"},
		{"ts", strconv.FormatInt(khronos, 10)},
		{"_rticket", strconv.FormatInt(ticket, 10)},
	}
}

// hgv3SignAppPost 组装一次完整的 App 请求，返回地址与请求头。
func hgv3SignAppPost(apiURL string, body []byte, deviceID, installID string) (string, map[string]string) {
	khronos := hongguoNow().Unix()
	ticket := hongguoNow().UnixMilli()
	// 部分 _rticket 会让签名落到服务端不认的分支，按秒级偏移寻找可用分支。
	address := ""
	query := ""
	for offset := int64(0); offset < 32; offset++ {
		ticket = hongguoNow().UnixMilli() + offset
		query = hgv3EncodeQuery(hgv3DeviceQueryPairs(deviceID, installID, khronos, ticket))
		address = apiURL + "?" + query
		if hgv3BranchOf(address, body, uint32(khronos)) != 1 {
			break
		}
	}
	random := uint32(hgv3RandInt(1 << 16))
	headers := map[string]string{
		"User-Agent":                hgv3UserAgent,
		"Accept":                    "application/json; charset=utf-8,application/x-protobuf",
		"Content-Type":              "application/json; charset=UTF-8",
		"x-xs-from-web":             "0",
		"x-ss-req-ticket":           strconv.FormatInt(ticket, 10),
		"x-tt-request-tag":          "t=0;n=0",
		"sdk-version":               "2",
		"passport-sdk-version":      "50561",
		"x-vc-bdturing-sdk-version": "3.7.2.cn",
		"x-ss-stub":                 strings.ToUpper(fmt.Sprintf("%x", md5.Sum(body))),
		"x-gorgon":                  hgv3XGorgon([]byte(query), body, uint32(khronos), random),
		"x-khronos":                 strconv.FormatInt(khronos, 10),
		"x-ladon":                   base64.StdEncoding.EncodeToString(hgv3BE32(uint32(khronos))),
		"x-argus":                   base64.StdEncoding.EncodeToString(hgv3LE32(uint32(khronos))),
		"x-helios":                  hgv3Helios(uint32(khronos), uint32(hgv3RandInt(1<<32))),
		"x-medusa":                  hgv3BuildMedusa(address, body, uint32(khronos), deviceID, hgv3VersionName),
		"x-tt-dt":                   "",
	}
	return address, headers
}
