//go:build android

package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

type nodeIdentity struct {
	NodeKey      string
	Hostname     string
	Platform     string
	Architecture string
	Mode         string
}

type deviceInfo struct {
	Serial       string `json:"serial"`
	Manufacturer string `json:"manufacturer"`
	Model        string `json:"model"`
	Device       string `json:"device"`
	Release      string `json:"release"`
	SDK          string `json:"sdk"`
	Fingerprint  string `json:"fingerprint"`
	ABI          string `json:"abi"`
}

func getProperty(ctx context.Context, name string) string {
	value, err := commandOutput(ctx, "getprop", name)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(value)
}

// ro.* values are immutable for this boot. Do not keep a failed startup read.
var bootProperties struct {
	sync.Mutex
	device *deviceInfo
}

func (runtimeValue *capabilityRuntime) deviceInfo(ctx context.Context) deviceInfo {
	bootProperties.Lock()
	defer bootProperties.Unlock()
	if bootProperties.device != nil {
		return *bootProperties.device
	}
	serial := getProperty(ctx, "ro.serialno")
	if serial == "" {
		serial = getProperty(ctx, "ro.boot.serialno")
	}
	if serial == "" {
		serial, _ = os.Hostname()
	}
	device := deviceInfo{
		Serial: serial, Manufacturer: getProperty(ctx, "ro.product.manufacturer"),
		Model: getProperty(ctx, "ro.product.model"), Device: getProperty(ctx, "ro.product.device"),
		Release: getProperty(ctx, "ro.build.version.release"), SDK: getProperty(ctx, "ro.build.version.sdk"),
		Fingerprint: getProperty(ctx, "ro.build.fingerprint"), ABI: getProperty(ctx, "ro.product.cpu.abi"),
	}
	if ctx.Err() == nil && device.SDK != "" && device.Model != "" {
		bootProperties.device = &device
	}
	return device
}

func (runtimeValue *capabilityRuntime) identity(ctx context.Context) nodeIdentity {
	return runtimeValue.deviceIdentity(runtimeValue.deviceInfo(ctx))
}

func (runtimeValue *capabilityRuntime) deviceIdentity(device deviceInfo) nodeIdentity {
	hostname := strings.Trim(device.Manufacturer+"-"+device.Model, "-")
	if hostname == "" {
		hostname = "android-" + device.Serial
	}
	nodeKey := runtimeValue.configuration.NodeKey
	if nodeKey == "" {
		nodeKey = "android:" + device.Serial
	}
	return nodeIdentity{NodeKey: nodeKey, Hostname: hostname, Platform: "android", Architecture: runtime.GOARCH, Mode: "android"}
}

func readText(path string, maximum int64) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	buffer := make([]byte, maximum)
	count, _ := file.Read(buffer)
	return string(buffer[:count])
}

func memoryValue(memory string, name string) int64 {
	for _, line := range strings.Split(memory, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && strings.TrimSuffix(fields[0], ":") == name {
			value, _ := strconv.ParseInt(fields[1], 10, 64)
			return value * 1024
		}
	}
	return 0
}

func (r *capabilityRuntime) heartbeatStatus(ctx context.Context, sampler *heartbeatTelemetry) (map[string]any, error) {
	signals := heartbeatSignals{interactive: true}
	if r.shell != nil {
		signals.shell = r.shell.State()
	}
	if r.rootd != nil {
		signals.root = r.rootd.State()
	}
	if r.bridge != nil {
		probeCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		raw, err := r.bridge.call(probeCtx, "/v1/status", map[string]bool{"probe": true})
		cancel()
		if fields, ok := raw.(map[string]any); err == nil && ok {
			if interactive, ok := fields["interactive"].(bool); ok {
				signals.interactive = interactive
			}
			signals.networkRevision, _ = fields["networkRevision"].(float64)
			permissions, _ := json.Marshal(fields["androidPermissions"])
			signals.permissions = string(permissions)
		}
	}
	now := time.Now()
	if !sampler.due(now, signals) {
		return nil, nil
	}
	sampler.lastFull, sampler.signals = now, signals
	return r.androidStatus(ctx, sampler)
}

func (runtimeValue *capabilityRuntime) machineStatus(ctx context.Context) (map[string]any, error) {
	return runtimeValue.androidStatus(ctx, nil)
}

func (runtimeValue *capabilityRuntime) androidStatus(ctx context.Context, sampler *heartbeatTelemetry) (map[string]any, error) {
	device := runtimeValue.deviceInfo(ctx)
	uptime := platformUptimeSeconds()
	memory := platformMemoryStatus()
	var revision float64
	if sampler != nil {
		revision = sampler.signals.networkRevision
	}
	networks := sampler.networkStatus(time.Now(), revision, func() (string, error) {
		return commandOutput(ctx, "sh", "-c", "ip -brief address 2>/dev/null || ip address")
	})
	var display displayInfo
	if runtimeValue.bridge == nil {
		display, _ = runtimeValue.displayInfo(ctx)
	}
	status := map[string]any{
		"sampledAt": time.Now().UTC().Format(time.RFC3339Nano), "hostname": runtimeValue.deviceIdentity(device).Hostname,
		"platform": "android", "release": device.Release, "architecture": runtime.GOARCH,
		"uptimeSeconds": uptime, "cpuCount": runtime.NumCPU(), "cpu": runtimeValue.cpuStatus(), "memory": memory,
		"ssh":    openSSHRuntime(),
		"native": map[string]any{"pid": os.Getpid(), "uid": os.Getuid(), "gid": os.Getgid(), "transport": "native", "privilegeMode": runtimeValue.configuration.PrivilegeMode, "androidBridge": runtimeValue.bridge != nil},
		"device": device, "display": display,
		"networks": strings.TrimSpace(networks), "allowedRoots": runtimeValue.roots,
		"rootEnabled": os.Geteuid() == 0, "processLimit": maxProcessCount,
	}
	// Use the APK's app-accessible APIs in every mode. An unprivileged Node
	// must not probe inaccessible battery/window Binder services, even when
	// dumpsys exits successfully with an error message in stdout.
	if runtimeValue.bridge != nil {
		statusCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		telemetry, err := runtimeValue.bridge.call(statusCtx, "/v1/status", map[string]any{})
		cancel()
		if err != nil {
			status["telemetryErrors"] = map[string]any{"androidBridge": err.Error()}
			status["androidPermissions"] = map[string]any{"error": err.Error()}
		} else if fields, ok := telemetry.(map[string]any); ok {
			for _, field := range []string{"battery", "focus", "disk", "telemetryErrors", "display", "androidPermissions"} {
				if value, exists := fields[field]; exists {
					status[field] = value
				}
			}
		}
		if fields, ok := status["androidPermissions"].(map[string]any); ok {
			root := os.Geteuid() == 0 || (runtimeValue.rootd != nil && runtimeValue.rootd.State() == "ready")
			fields["root"] = root
			if root {
				fields["screenCapture"] = "ready"
			}
		}
	} else if os.Geteuid() == 0 {
		if battery, err := commandOutputLimitedStatus(ctx, "dumpsys", "battery"); err == nil {
			status["battery"] = battery
		}
		if windows, err := commandOutputLimitedStatus(ctx, "dumpsys", "window"); err == nil {
			var focus []string
			for _, line := range strings.Split(windows, "\n") {
				if strings.Contains(line, "mCurrentFocus") || strings.Contains(line, "mFocusedApp") {
					focus = append(focus, strings.TrimSpace(line))
					if len(focus) == 4 {
						break
					}
				}
			}
			status["focus"] = strings.Join(focus, "\n")
		}
	} else {
		status["telemetryErrors"] = map[string]any{"battery": "Android app bridge unavailable", "focus": "Android app bridge unavailable"}
	}
	if _, exists := status["disk"]; !exists {
		storage := "/data"
		if filepath.IsAbs(runtimeValue.configuration.IdentityFile) {
			storage = filepath.Dir(runtimeValue.configuration.IdentityFile)
		}
		status["disk"] = diskStatus([]string{storage})
	}
	var state string
	if runtimeValue.shell != nil {
		state = runtimeValue.shell.State()
	}
	if state != "ready" {
		status["processCount"], _ = systemProcessCount()
		runtimeValue.processMu.Lock()
		status["managedProcesses"] = len(runtimeValue.processes)
		runtimeValue.processMu.Unlock()
	}
	if runtimeValue.shell != nil {
		status["androidShell"] = map[string]any{"state": state, "targetUid": 2000}
		if state == "ready" {
			// Counts must describe the worker's process table and jobs.
			countCtx, cancel := context.WithTimeout(ctx, time.Second)
			raw, err := runtimeValue.shellCall(countCtx, "process", json.RawMessage(`{"action":"count"}`))
			cancel()
			var counts struct{ ProcessCount, ManagedRetained int }
			if err == nil && json.Unmarshal(raw, &counts) == nil {
				status["processCount"] = counts.ProcessCount
				status["managedProcesses"] = counts.ManagedRetained
			}
		}
		if permissions, ok := status["androidPermissions"].(map[string]any); ok {
			if state == "ready" {
				permissions["screenCapture"] = "ready"
			} else {
				permissions["screenCapture"] = "shell_unavailable"
			}
		}
	}
	if r := runtimeValue.rootd; r != nil {
		worker := map[string]any{"state": r.State(), "targetUid": 0}
		if detail := r.LastError(); detail != "" {
			worker["error"] = detail
		}
		status["rootdWorker"] = worker
	}
	return status, nil
}

func commandOutputLimitedStatus(ctx context.Context, name string, args ...string) (string, error) {
	output, _, err := commandOutputLimited(ctx, 64*1024, name, args...)
	return strings.TrimSpace(output), err
}

func (runtimeValue *capabilityRuntime) advertisedCapabilities(context.Context) map[string]any {
	rootWorkerReady := runtimeValue.rootd != nil && runtimeValue.rootd.State() == "ready"
	rootEnabled := os.Geteuid() == 0 || rootWorkerReady
	bridgeEnabled := runtimeValue.bridge != nil
	result := map[string]any{
		"appServer": false, "shell": false, "files": true, "processes": true, "pty": false,
		"filePreviewV1":    true,
		"fileProbeV1":      true,
		"portSitesV1":      true,
		"fileChunkedWrite": true,
		"codexSessions":    false,
		"ssh":              BundledOpenSSH == "true", "sshProtocolVersion": 1, "sshFeatures": []string{"exec", "shell", "pty", "sftp"},
		"screen": rootEnabled || bridgeEnabled, "input": rootEnabled || bridgeEnabled,
		"reverseChannel": true, "nativePaths": true, "rootAvailable": rootEnabled,
		"nodeMode": "android", "transport": "native", "privilegeMode": runtimeValue.configuration.PrivilegeMode,
		"screenBackend":   map[bool]string{true: "android-api", false: "system"}[bridgeEnabled && !rootEnabled],
		"permissionModel": map[bool]string{true: "android-user-grants", false: "root-provider"}[!rootEnabled],
	}
	if s := runtimeValue.shell; s != nil {
		result["screenBackend"] = "adb-shell"
		result["permissionModel"] = "wireless-debugging"
		result["androidShellState"] = s.State()
	}
	if runtimeValue.rootd != nil {
		result["rootdWorkerState"] = runtimeValue.rootd.State()
		if rootWorkerReady {
			result["screenBackend"] = "root-worker"
			result["permissionModel"] = "root-provider"
		}
	}
	return result
}

func systemProcessList(ctx context.Context) (any, error) {
	const maximum = 1024 * 1024
	output, truncated, err := commandOutputLimited(ctx, maximum, "ps", "-A", "-o", "PID,PPID,USER,STAT,NAME,ARGS")
	if err != nil {
		return nil, err
	}
	return map[string]any{"format": "android-ps", "output": output, "truncated": truncated, "maxBytes": maximum}, nil
}
