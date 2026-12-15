package node

import "errors"

func ptyBackendName() string { return "unsupported" }
func startPTYProcess(string, []string, string, int, int, *outputBuffer) (*ptyProcessHandle, error) {
	return nil, errors.New("PTY capability is not available on Android")
}
