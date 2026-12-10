package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The fixture image is readable by application packages in Program Files. This
// test never grants a sandbox access to account data or any working directory.
func containerDNSFixture(path, mode, relay, direct string) error {
	env := windows.NewLazySystemDLL("userenv.dll")
	id, err := windows.GenerateGUID()
	if err != nil {
		return err
	}
	name := windows.StringToUTF16Ptr("MiraDnsFixture." + id.String()[1:37])
	var sid *windows.SID
	h, _, _ := env.NewProc("CreateAppContainerProfile").Call(uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(name)), 0, 0, uintptr(unsafe.Pointer(&sid)))
	if int32(h) < 0 {
		return fmt.Errorf("create app container %#x", uint32(h))
	}
	defer env.NewProc("DeleteAppContainerProfile").Call(uintptr(unsafe.Pointer(name)))
	defer windows.FreeSid(sid)
	attrs, err := windows.NewProcThreadAttributeList(2)
	if err != nil {
		return err
	}
	defer attrs.Delete()
	caps := struct {
		SID             *windows.SID
		Caps            *windows.SIDAndAttributes
		Count, Reserved uint32
	}{SID: sid}
	var networks []windows.SIDAndAttributes
	if mode == "networkcaps" {
		for _, capability := range []windows.WELL_KNOWN_SID_TYPE{windows.WinCapabilityInternetClientSid, windows.WinCapabilityPrivateNetworkClientServerSid} {
			s, e := windows.CreateWellKnownSid(capability)
			if e != nil {
				return e
			}
			networks = append(networks, windows.SIDAndAttributes{Sid: s, Attributes: windows.SE_GROUP_ENABLED})
		}
		caps.Caps, caps.Count = &networks[0], uint32(len(networks))
	}
	if err := attrs.Update(0x20009, unsafe.Pointer(&caps), unsafe.Sizeof(caps)); err != nil {
		return err
	}
	var policy uint32 = 1
	if mode == "lpac" {
		if err := attrs.Update(0x2000f, unsafe.Pointer(&policy), unsafe.Sizeof(policy)); err != nil {
			return err
		}
	}
	rule := "-p=" + sid.String()
	admin := filepath.Join(os.Getenv("SystemRoot"), "System32", "CheckNetIsolation.exe")
	if result, err := exec.Command(admin, "LoopbackExempt", "-a", rule).CombinedOutput(); err != nil {
		return fmt.Errorf("temporary package loopback exemption: %w (%s)", err, result)
	}
	defer exec.Command(admin, "LoopbackExempt", "-d", rule).Run()
	args := []string{path, "dns-only", mode, relay, direct}
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	si := windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	si.Cb = uint32(unsafe.Sizeof(si))
	var proc windows.ProcessInformation
	err = windows.CreateProcess(windows.StringToUTF16Ptr(path), windows.StringToUTF16Ptr(windows.ComposeCommandLine(args)), nil, nil, false, windows.EXTENDED_STARTUPINFO_PRESENT, nil, windows.StringToUTF16Ptr(filepath.Dir(path)), &si.StartupInfo, &proc)
	runtime.KeepAlive(caps)
	runtime.KeepAlive(networks)
	if err != nil {
		return fmt.Errorf("start fixture in %s: %w", dir, err)
	}
	defer windows.CloseHandle(proc.Process)
	defer windows.CloseHandle(proc.Thread)
	res, err := windows.WaitForSingleObject(proc.Process, 30000)
	if err != nil {
		return err
	}
	if res != windows.WAIT_OBJECT_0 {
		windows.TerminateProcess(proc.Process, 1)
		return fmt.Errorf("fixture timed out")
	}
	var code uint32
	if err := windows.GetExitCodeProcess(proc.Process, &code); err != nil {
		return err
	}
	fmt.Printf("sandbox %s: started=%t dnsAnswered=%t gateway=%t childStarted=%t childDirect=%t childPeer=%t enginePeer=%t nativeChildError=%d\n",
		mode, code&1 != 0, code&2 != 0, code&4 != 0, code&8 != 0, code&16 != 0, code&32 != 0, code&64 != 0, code>>8)
	return nil
}

// Launch using the sandbox's existing token and no redirected console handles.
// Record a launch error separately from the ordinary child's TCP result.
func probeContainerChild(path, direct string) uint32 {
	args := []string{path, "child-direct", direct}
	var si windows.StartupInfo
	si.Cb = uint32(unsafe.Sizeof(si))
	var process windows.ProcessInformation
	err := windows.CreateProcess(windows.StringToUTF16Ptr(path), windows.StringToUTF16Ptr(windows.ComposeCommandLine(args)), nil, nil, false, 0, nil, nil, &si, &process)
	if err != nil {
		if errno, ok := err.(windows.Errno); ok {
			return uint32(errno) << 8
		}
		return 0
	}
	defer windows.CloseHandle(process.Thread)
	defer windows.CloseHandle(process.Process)
	state, err := windows.WaitForSingleObject(process.Process, 5000)
	if err != nil || state != windows.WAIT_OBJECT_0 {
		windows.TerminateProcess(process.Process, 1)
		return 8
	}
	var code uint32
	if windows.GetExitCodeProcess(process.Process, &code) == nil && code == 0 {
		return 8 | 16
	}
	return 8
}
