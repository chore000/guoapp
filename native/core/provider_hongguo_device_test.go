package core

import (
	"os"
	"path/filepath"
	"testing"
)

// TestHongguoDeviceOverride 验证导入的真实设备身份优先于本地生成。
func TestHongguoDeviceOverride(t *testing.T) {
	directory := t.TempDir()
	d := &Downloader{cfg: Config{dataDir: directory}, providerHosts: map[string]string{}}

	generatedDevice, generatedInstall := d.hongguoMediaDevice()
	if generatedDevice == "" || generatedInstall == "" {
		t.Fatal("未导入时应回退到本地生成的身份")
	}

	path := filepath.Join(directory, hongguoDeviceOverrideFile)
	if err := os.WriteFile(path, []byte(`{"deviceId":"3731082099830167","installId":"709657626161795"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	deviceID, installID := d.hongguoMediaDevice()
	if deviceID != "3731082099830167" || installID != "709657626161795" {
		t.Fatalf("导入后应使用真实身份，实际 %s / %s", deviceID, installID)
	}
	if deviceID == generatedDevice {
		t.Fatal("导入身份应覆盖本地生成的设备号")
	}

	// 非法内容必须被忽略，避免把空身份带进签名。
	if err := os.WriteFile(path, []byte(`{"deviceId":"abc","installId":""}`), 0o600); err != nil {
		t.Fatal(err)
	}
	deviceID, _ = d.hongguoMediaDevice()
	if deviceID == "abc" || deviceID == "" {
		t.Fatalf("非法导入内容应回退到生成身份，实际 %s", deviceID)
	}
}
