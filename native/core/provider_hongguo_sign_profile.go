package core

import (
	"encoding/hex"
	"os"
	"strconv"
	"strings"
	"sync"
)

// hongguoSignProfile 是一套「签名库档位」常量。红果服务端在不同时期只接受特定档位：
// 2026-11-23 起，播放/取流要求 v04.06.04 档常量，且 x-medusa 消息 21 号字段必须是真机状态值；
// 官方 App 7.4.5.32 使用的是 v04.10.03 档（gorgon 标志 04 05）。
//
// 档位差异不是算法差异，而是同一算法的常量与信封字段：换档时只改数据，不改代码。
// 可用 ZGJ_HONGGUO_SIGN_PROFILE 切换，文档见 README「红果取流：签名档位」。
type hongguoSignProfile struct {
	Name string
	// SDKCode 是签名库版本号（0x04060400 = v04.06.04，0x040a0300 = v04.10.03），
	// 同时作为 x-gorgon 的输入常量与 x-medusa 9 号字段。
	SDKCode uint32
	// Flags 是 gorgon 头第 5/6 字节、medusa 10 号字段与密文前缀共用的两字节标志。
	Flags [2]byte
	// License 是渠道/许可证号，用于 medusa 6 号字段与 helios。
	License string
	// Model 是机型串，用于 medusa 4 号字段与 helios。
	Model string
	// MessageVersion 写入 medusa 8 号字段，EnvVersion 写入 env 6 号字段。
	MessageVersion string
	EnvVersion     string
	// KeyHash / VersionBlob 是 medusa 加密用的派生密钥种子与信封版本块。
	KeyHash     string
	VersionBlob string
	// DeviceStatus 是 medusa 21 号字段（设备状态）：真机 369，模拟器 377（服务端拒收）。
	DeviceStatus int64
}

var hongguoSignProfileDefault = hongguoSignProfile{
	Name:           "v04.06.04",
	SDKCode:        67503104, // 0x04060400
	Flags:          [2]byte{0x40, 0x01},
	License:        "1588093228",
	Model:          "8662",
	MessageVersion: "v04.06.04-ml-android",
	EnvVersion:     "v04.06.04.03-bugfix",
	KeyHash:        "8ebdfa3806ecc5cee79423e6029ed82540bc2218bb7eaef71cb691f7aa8aa2f5",
	VersionBlob:    "03000000f7e85ffad7d7dc3bd62ac87057cf6118",
	DeviceStatus:   369,
}

// hongguoSignProfileV041003 对齐官方 App 7.4.5.32 的签名库档位。
// 目前只用于对照实验：服务端在 2026-11-23 之后对播放/取流一侧仍只接受 v04.06.04，
// 擅自切到这档会稳定拿到空包。License / KeyHash / VersionBlob 尚未从 App 中取全，
// 这里沿用默认档，可用 ZGJ_HONGGUO_LICENSE 等环境变量覆盖。
var hongguoSignProfileV041003 = hongguoSignProfile{
	Name:           "v04.10.03",
	SDKCode:        67764992, // 0x040a0300
	Flags:          [2]byte{0x04, 0x05},
	License:        "1588093228",
	Model:          "xiaomi_8662_64",
	MessageVersion: "v04.10.03-ml-android",
	EnvVersion:     "v04.10.03.04-bugfix",
	KeyHash:        "8ebdfa3806ecc5cee79423e6029ed82540bc2218bb7eaef71cb691f7aa8aa2f5",
	VersionBlob:    "03000000f7e85ffad7d7dc3bd62ac87057cf6118",
	DeviceStatus:   369,
}

var hongguoSignProfileOnce struct {
	sync.Once
	profile hongguoSignProfile
}

// hongguoSignProfileFor 按名称选档；未知名称回退默认档，避免配错环境变量把功能改坏。
func hongguoSignProfileFor(name string) hongguoSignProfile {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "v04.10.03", "041003", "app-7.4.5.32":
		return hongguoSignProfileV041003
	default:
		return hongguoSignProfileDefault
	}
}

// hongguoSignProfileCurrent 返回当前生效的签名档位（含环境变量覆盖），结果只解析一次。
func hongguoSignProfileCurrent() hongguoSignProfile {
	hongguoSignProfileOnce.Do(func() {
		hongguoSignProfileOnce.profile = applyHongguoSignProfileOverrides(
			hongguoSignProfileFor(os.Getenv("ZGJ_HONGGUO_SIGN_PROFILE")))
	})
	return hongguoSignProfileOnce.profile
}

// applyHongguoSignProfileOverrides 把环境变量单项覆盖套到档位上。
// 单独拆出来是为了可测：sync.Once 与全局环境变量不好在测试里反复装载。
func applyHongguoSignProfileOverrides(profile hongguoSignProfile) hongguoSignProfile {
	if raw := strings.TrimSpace(os.Getenv("ZGJ_HONGGUO_LICENSE")); raw != "" {
		profile.License = raw
	}
	if raw := strings.TrimSpace(os.Getenv("ZGJ_HONGGUO_MODEL")); raw != "" {
		profile.Model = raw
	}
	if raw := strings.TrimSpace(os.Getenv("ZGJ_HONGGUO_SDK_CODE")); raw != "" {
		if value, err := strconv.ParseUint(strings.TrimPrefix(strings.ToLower(raw), "0x"), parseBase(raw), 32); err == nil {
			profile.SDKCode = uint32(value)
		}
	}
	if raw := strings.TrimSpace(os.Getenv("ZGJ_HONGGUO_SIGN_FLAGS")); raw != "" {
		if decoded, err := hex.DecodeString(strings.TrimPrefix(strings.ToLower(raw), "0x")); err == nil && len(decoded) == 2 {
			profile.Flags = [2]byte{decoded[0], decoded[1]}
		}
	}
	if raw := strings.TrimSpace(os.Getenv("ZGJ_HONGGUO_DEVICE_STATUS")); raw != "" {
		if value, err := strconv.ParseInt(raw, 10, 64); err == nil && value > 0 {
			profile.DeviceStatus = value
		}
	}
	// medusa 信封版本块（前 4 字节是版本前缀：03000000 = 旧版 3，05000000 = 新版 5）。
	// 《短剧之家》实测 2026-11-23 起服务端只认前缀 5，但我们用前缀 3 一直成功——
	// 服务端按设备身份分层判定。留这个口子：哪天对我们这层收紧，改环境变量即可，不用发版。
	if raw := strings.TrimSpace(os.Getenv("ZGJ_HONGGUO_MEDUSA_BLOB")); raw != "" {
		clean := strings.TrimPrefix(strings.ToLower(raw), "0x")
		if decoded, err := hex.DecodeString(clean); err == nil && len(decoded) >= 4 && len(decoded)%4 == 0 {
			profile.VersionBlob = clean
		}
	}
	return profile
}

// flagsBytes 返回 medusa 10 号字段 / 密文前缀使用的 8 字节标志。
func (profile hongguoSignProfile) flagsBytes() []byte {
	return []byte{profile.Flags[0], profile.Flags[1], 0, 0, 0, 0, 0, 0}
}

func parseBase(raw string) int {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(raw)), "0x") {
		return 16
	}
	return 10
}
