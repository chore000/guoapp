package core

import (
	"crypto/md5"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
)

// 红果漫剧（com.kylin.read / aid 8704）取流通道。
//
// 与红果短剧（novelread / aid 8662）共用同一套 video_model 协议，但域名、aid、
// 渠道与版本不同；实测短剧通道返回 HTTP 200 + 0 字节时，这条通道仍能正常下发 1080p。
// 参数取自漫剧 App 7.2.7.32 的真实请求，站方调整版本后需要同步更新。
const (
	hongguoManjuBaseURL     = "https://api5-sinfnormal.fqnovel.com"
	hongguoManjuAid         = "8704"
	hongguoManjuAppName     = "kylin_read"
	hongguoManjuChannel     = "huawei_8704_64"
	hongguoManjuVersionCode = "72732"
	hongguoManjuVersionName = "7.2.7.32"
	hongguoManjuUserAgent   = "com.kylin.read/72732 (Linux; U; Android 9; zh_CN; VER-AN10; Build/PQ3A.190705.11121748;tt-ok/3.12.13.20)"
	hongguoManjuROM         = "PQ3A.190705.11121748 release-keys"
)

type hongguoManjuCredential struct {
	DeviceID  string
	InstallID string
	CDID      string
	Klink     string
}

func hongguoManjuQueryPairs(credential hongguoManjuCredential, khronos, ticket int64) [][2]string {
	code := hongguoManjuVersionCode
	return [][2]string{
		{"device_platform", "android"}, {"os", "android"}, {"ssmix", "a"},
		{"_rticket", strconv.FormatInt(ticket, 10)},
		{"channel", hongguoManjuChannel}, {"aid", hongguoManjuAid}, {"app_name", hongguoManjuAppName},
		{"version_code", code}, {"version_name", hongguoManjuVersionName},
		{"manifest_version_code", code}, {"update_version_code", code},
		{"device_type", "VER-AN10"}, {"device_brand", "HONOR"}, {"language", "zh"},
		{"os_api", "28"}, {"os_version", "9"}, {"ac", "wifi"},
		{"host_abi", "arm64-v8a"}, {"dragon_device_type", "pad"},
		{"pv_player", code}, {"compliance_status", "0"}, {"need_personal_recommend", "1"},
		{"player_so_load", "1"}, {"is_android_pad_screen", "1"},
		{"rom_version", hongguoManjuROM},
		{"iid", credential.InstallID}, {"device_id", credential.DeviceID},
		{"klink_egdi", credential.Klink}, {"cdid", credential.CDID},
		{"ts", strconv.FormatInt(khronos, 10)},
	}
}

// hgv3SignManjuPost 用漫剧 App 的渠道参数组装一次带完整签名的请求。
func hgv3SignManjuPost(apiURL string, body []byte, credential hongguoManjuCredential) (string, map[string]string) {
	khronos := hongguoNow().Unix()
	ticket := hongguoNow().UnixMilli()
	address := ""
	query := ""
	for offset := int64(0); offset < 32; offset++ {
		ticket = hongguoNow().UnixMilli() + offset
		query = hgv3EncodeQuery(hongguoManjuQueryPairs(credential, khronos, ticket))
		address = apiURL + "?" + query
		if hgv3BranchOf(address, body, uint32(khronos)) != 1 {
			break
		}
	}
	random := uint32(hgv3RandInt(1 << 16))
	headers := map[string]string{
		"User-Agent":                hongguoManjuUserAgent,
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
		"x-medusa":                  hgv3BuildMedusa(address, body, uint32(khronos), credential.DeviceID, hongguoManjuVersionName),
		"x-tt-dt":                   "",
	}
	return address, headers
}
