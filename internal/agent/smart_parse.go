package agent

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/guionardo/roost/internal/protocol"
)

const smartDriveErrorRemedy = "Install or upgrade smartmontools (7.0+ for JSON output) or check -smartctl and device support."

type smartDevice struct {
	Name string
	Type string
}

func parseSmartScan(stdout []byte) ([]smartDevice, error) {
	var raw struct {
		Devices []struct {
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"devices"`
	}
	if err := json.Unmarshal(stdout, &raw); err != nil {
		return nil, err
	}
	devices := make([]smartDevice, 0, len(raw.Devices))
	for _, d := range raw.Devices {
		if d.Name == "" {
			continue
		}
		devices = append(devices, smartDevice{Name: d.Name, Type: d.Type})
	}
	return devices, nil
}

func parseSmartDrive(device string, stdout []byte, exitCode int) (protocol.SmartDrive, error) {
	var raw struct {
		Model       string `json:"model_name"`
		DeviceModel string `json:"scsi_model_name"`
		NVMeModel   string `json:"nvme_model_number"`
		Device      struct {
			Model string `json:"model_name"`
		} `json:"device"`
		SmartStatus *struct {
			Passed *bool `json:"passed"`
		} `json:"smart_status"`
		Temperature *struct {
			Current *float64 `json:"current"`
		} `json:"temperature"`
		NVMeLog *struct {
			PercentageUsed *float64 `json:"percentage_used"`
			Temperature    *float64 `json:"temperature"`
		} `json:"nvme_smart_health_information_log"`
		ATASmartAttributes *struct {
			Table []struct {
				ID    int      `json:"id"`
				Value *float64 `json:"value"`
				Raw   *struct {
					Value *int64 `json:"value"`
				} `json:"raw"`
			} `json:"table"`
		} `json:"ata_smart_attributes"`
	}
	if err := json.Unmarshal(stdout, &raw); err != nil {
		return protocol.SmartDrive{}, err
	}

	model := raw.Model
	if model == "" {
		model = raw.Device.Model
	}
	if model == "" {
		model = raw.DeviceModel
	}
	if model == "" {
		model = raw.NVMeModel
	}

	var table []struct {
		ID    int      `json:"id"`
		Value *float64 `json:"value"`
		Raw   *struct {
			Value *int64 `json:"value"`
		} `json:"raw"`
	}
	if raw.ATASmartAttributes != nil {
		table = raw.ATASmartAttributes.Table
	}
	if raw.SmartStatus == nil && model == "" && raw.Temperature == nil && raw.NVMeLog == nil && len(table) == 0 {
		return protocol.SmartDrive{}, errors.New("smartctl returned no drive information")
	}

	d := protocol.SmartDrive{Device: device, Model: model, Health: "unknown"}
	if raw.SmartStatus != nil && raw.SmartStatus.Passed != nil {
		if *raw.SmartStatus.Passed {
			d.Health = "passed"
		} else {
			d.Health = "failed"
		}
	}
	if exitCode&8 != 0 {
		d.Health = "failed"
	}

	if raw.Temperature != nil && raw.Temperature.Current != nil {
		v := *raw.Temperature.Current
		d.TemperatureC = &v
	} else if raw.NVMeLog != nil && raw.NVMeLog.Temperature != nil {
		v := *raw.NVMeLog.Temperature
		if v > 200 {
			v -= 273.15
		}
		d.TemperatureC = &v
	}

	if raw.NVMeLog != nil && raw.NVMeLog.PercentageUsed != nil {
		v := *raw.NVMeLog.PercentageUsed
		if v >= 0 && v <= 100 {
			d.WearPercent = &v
		}
	} else {
		for _, attr := range table {
			if (attr.ID == 177 || attr.ID == 233) && attr.Value != nil {
				v := *attr.Value
				if v >= 0 && v <= 100 {
					w := 100 - v
					d.WearPercent = &w
					break
				}
			}
		}
	}

	for _, attr := range table {
		if attr.ID == 5 && attr.Raw != nil && attr.Raw.Value != nil && *attr.Raw.Value >= 0 {
			v := uint64(*attr.Raw.Value)
			d.ReallocatedSectors = &v
			break
		}
	}
	return d, nil
}

func smartctlErrorMessage(stdout []byte) string {
	var raw struct {
		Smartctl struct {
			Messages []struct {
				String   string `json:"string"`
				Severity string `json:"severity"`
			} `json:"messages"`
		} `json:"smartctl"`
	}
	if json.Unmarshal(stdout, &raw) != nil {
		return ""
	}
	fallback := ""
	for _, m := range raw.Smartctl.Messages {
		line := firstNonEmptyLine(m.String)
		if line == "" {
			continue
		}
		if strings.EqualFold(m.Severity, "error") || isSmartPermissionError([]byte(line)) {
			return line
		}
		if fallback == "" {
			fallback = line
		}
	}
	return fallback
}

func isSmartPermissionError(output []byte) bool {
	lower := strings.ToLower(string(output))
	for _, marker := range []string{
		"permission denied",
		"operation not permitted",
		"must be root",
		"administrator",
		"access is denied",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func smartMissingToolRemedy(goos string) string {
	switch goos {
	case "windows":
		return `Install smartmontools 7.0+ for Windows, add smartctl.exe to PATH or pass -smartctl C:\path\to\smartctl.exe.`
	case "darwin":
		return "Install smartmontools 7.0+ (for example: brew install smartmontools) and make smartctl available on PATH or pass -smartctl."
	default:
		return "Install smartmontools 7.0+ (package 'smartmontools') and make smartctl available on PATH or pass -smartctl /path/to/smartctl."
	}
}

func smartPermissionRemedy(goos string) string {
	switch goos {
	case "windows":
		return "Install smartmontools 7.0+, then run the agent with an account allowed to read physical drives (elevated task or a privileged smartctl wrapper); set -smartctl if smartctl.exe is not on PATH."
	case "darwin":
		return "Grant the agent read-only access to the disk devices (or run with sufficient privileges) and install smartmontools 7.0+ (brew install smartmontools)."
	default:
		return "Grant the non-root agent read-only SMART access to the device (udev/group permissions or a sudoers-allowed smartctl wrapper) and point -smartctl at it; install smartmontools 7.0+ if missing."
	}
}
