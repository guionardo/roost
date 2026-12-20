package agent

import (
	"math"
	"strings"
	"testing"
)

const smartScanFixture = `{"devices":[{"name":"/dev/sda","type":"sat"},{"name":"/dev/nvme0","type":"nvme"}]}`

const smartATAFixture = `{
  "model_name":"Samsung SSD 870",
  "smart_status":{"passed":true},
  "temperature":{"current":42},
  "ata_smart_attributes":{"table":[
    {"id":5,"name":"Reallocated_Sector_Ct","raw":{"value":8}},
    {"id":177,"name":"Wear_Leveling_Count","value":88,"raw":{"value":88}}
  ]}
}`

const smartNVMeFixture = `{
  "model_name":"WD Black SN770",
  "smart_status":{"passed":true},
  "temperature":{"current":36.5},
  "nvme_smart_health_information_log":{"percentage_used":3,"temperature":310}
}`

func TestParseSmartScan(t *testing.T) {
	devices, err := parseSmartScan([]byte(smartScanFixture))
	if err != nil {
		t.Fatalf("parse scan: %v", err)
	}
	if len(devices) != 2 || devices[0] != (smartDevice{Name: "/dev/sda", Type: "sat"}) ||
		devices[1] != (smartDevice{Name: "/dev/nvme0", Type: "nvme"}) {
		t.Fatalf("devices = %+v", devices)
	}
	empty, err := parseSmartScan([]byte(`{"devices":[{"name":""},{"name":"/dev/sdb","type":"ata"}]}`))
	if err != nil || len(empty) != 1 || empty[0].Name != "/dev/sdb" {
		t.Fatalf("filtered = %+v, %v", empty, err)
	}
	if _, err := parseSmartScan([]byte("not-json")); err == nil {
		t.Fatal("invalid scan JSON must error")
	}
}

func TestParseSmartDriveATA(t *testing.T) {
	d, err := parseSmartDrive("/dev/sda", []byte(smartATAFixture), 0)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if d.Device != "/dev/sda" || d.Model != "Samsung SSD 870" || d.Health != "passed" || d.Error != "" {
		t.Fatalf("drive = %+v", d)
	}
	if d.TemperatureC == nil || *d.TemperatureC != 42 {
		t.Fatalf("temperature = %v", d.TemperatureC)
	}
	if d.WearPercent == nil || *d.WearPercent != 12 {
		t.Fatalf("wear = %v", d.WearPercent)
	}
	if d.ReallocatedSectors == nil || *d.ReallocatedSectors != 8 {
		t.Fatalf("reallocated = %v", d.ReallocatedSectors)
	}
}

func TestParseSmartDriveNVMe(t *testing.T) {
	d, err := parseSmartDrive("/dev/nvme0", []byte(smartNVMeFixture), 0)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if d.Model != "WD Black SN770" || d.Health != "passed" {
		t.Fatalf("drive = %+v", d)
	}
	if d.TemperatureC == nil || *d.TemperatureC != 36.5 {
		t.Fatalf("temperature = %v", d.TemperatureC)
	}
	if d.WearPercent == nil || *d.WearPercent != 3 {
		t.Fatalf("wear = %v", d.WearPercent)
	}
	if d.ReallocatedSectors != nil {
		t.Fatalf("reallocated = %v, want nil", *d.ReallocatedSectors)
	}
}

func TestParseSmartDriveNVMeKelvinFallback(t *testing.T) {
	fixture := `{"model_name":"WD","temperature":{"current":null},"nvme_smart_health_information_log":{"temperature":310}}`
	d, err := parseSmartDrive("/dev/nvme0", []byte(fixture), 0)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if d.TemperatureC == nil || math.Abs(*d.TemperatureC-36.85) > 0.001 {
		t.Fatalf("temperature = %v, want ~36.85", d.TemperatureC)
	}
}

func TestParseSmartDriveHealthAndMissingAttrs(t *testing.T) {
	cases := []struct {
		name     string
		fixture  string
		exitCode int
		health   string
	}{
		{"failed", `{"model_name":"X","smart_status":{"passed":false}}`, 0, "failed"},
		{"unknown", `{"model_name":"X"}`, 0, "unknown"},
		{"exit bit 3", `{"model_name":"X"}`, 8, "failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, err := parseSmartDrive("/dev/sda", []byte(tc.fixture), tc.exitCode)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if d.Health != tc.health {
				t.Fatalf("health = %q, want %q", d.Health, tc.health)
			}
			if d.WearPercent != nil || d.ReallocatedSectors != nil || d.TemperatureC != nil {
				t.Fatalf("unexpected attributes: %+v", d)
			}
		})
	}

	d, err := parseSmartDrive("/dev/sda", []byte(`{"model_name":"X","ata_smart_attributes":{"table":[{"id":233,"name":"Media_Wearout_Indicator","value":70}]}}`), 0)
	if err != nil {
		t.Fatalf("parse wearout: %v", err)
	}
	if d.WearPercent == nil || *d.WearPercent != 30 {
		t.Fatalf("wear = %v, want 30", d.WearPercent)
	}
}

func TestParseSmartDriveInvalidJSON(t *testing.T) {
	for _, raw := range []string{"not-json", ""} {
		if _, err := parseSmartDrive("/dev/sda", []byte(raw), 0); err == nil {
			t.Fatalf("parse(%q) should error", raw)
		}
	}
}

func TestIsSmartPermissionError(t *testing.T) {
	for _, text := range []string{
		"Permission denied",
		"smartctl open device: /dev/sda failed: Operation not permitted",
		"smartctl: must be root",
		"Run as Administrator",
		"Access is denied",
	} {
		if !isSmartPermissionError([]byte(text)) {
			t.Errorf("expected permission error for %q", text)
		}
	}
	if isSmartPermissionError([]byte(`{"smartctl":{"messages":[{"string":"Device does not support SMART"}]}}`)) {
		t.Fatal("unsupported device is not a permission error")
	}
}

func TestSmartRemedies(t *testing.T) {
	for _, goos := range []string{"linux", "windows", "darwin"} {
		for _, text := range []string{smartMissingToolRemedy(goos), smartPermissionRemedy(goos)} {
			lower := strings.ToLower(text)
			if !strings.Contains(lower, "smartmontools") || !strings.Contains(text, "7.0") {
				t.Errorf("%s remedy lacks smartmontools/7.0: %q", goos, text)
			}
			if !strings.Contains(text, "PATH") && !strings.Contains(text, "-smartctl") &&
				!strings.Contains(lower, "package") && !strings.Contains(lower, "brew") {
				t.Errorf("%s remedy lacks actionable instruction: %q", goos, text)
			}
		}
	}
	if !strings.Contains(smartDriveErrorRemedy, "smartmontools") || !strings.Contains(smartDriveErrorRemedy, "7.0") {
		t.Errorf("drive error remedy lacks smartmontools/7.0: %q", smartDriveErrorRemedy)
	}
	for _, text := range []string{smartMissingToolRemedy("plan9"), smartPermissionRemedy("plan9")} {
		if !strings.Contains(strings.ToLower(text), "smartmontools") || !strings.Contains(text, "7.0") {
			t.Errorf("fallback remedy = %q", text)
		}
	}
}
