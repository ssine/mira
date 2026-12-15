//go:build linux && !android

package node

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// Only an explicit process list --system reads command lines. Telemetry uses
// systemProcessCount, which only counts numeric directories.
func systemProcessList(ctx context.Context) (any, error) {
	const maximum = 1 << 20
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var pids []int
	for _, e := range entries {
		if n, err := strconv.Atoi(e.Name()); err == nil && e.IsDir() {
			pids = append(pids, n)
		}
	}
	slices.Sort(pids)
	var system unix.Sysinfo_t
	if err := unix.Sysinfo(&system); err != nil {
		return nil, err
	}
	totalBytes := float64(system.Totalram) * float64(system.Unit)
	ticks := linuxClockTicks()
	out := boundedCommandBuffer{limit: maximum}
	oneLine := strings.NewReplacer("\n", " ", "\r", " ")
	for _, pid := range pids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		dir := filepath.Join("/proc", strconv.Itoa(pid))
		stat, err := os.ReadFile(filepath.Join(dir, "stat"))
		if err != nil {
			continue // The process may have exited since ReadDir.
		}
		line, name := linuxProcessLine(pid, string(stat), float64(system.Uptime), totalBytes, ticks)
		if line == "" {
			continue
		}
		_, _ = io.WriteString(&out, line)
		file, err := os.Open(filepath.Join(dir, "cmdline"))
		var args []byte
		if err == nil {
			args, _ = io.ReadAll(io.LimitReader(file, int64(maximum-len(out.data)+1)))
			file.Close()
		}
		text := strings.ReplaceAll(strings.TrimRight(string(args), "\x00"), "\x00", " ")
		if text == "" {
			text = "[" + name + "]"
		}
		_, _ = io.WriteString(&out, oneLine.Replace(text)+"\n")
		if out.truncated {
			break
		}
	}
	result, truncated := out.result()
	return map[string]any{"format": "ps", "output": result, "truncated": truncated, "maxBytes": maximum}, nil
}

func linuxClockTicks() float64 {
	data, _ := os.ReadFile("/proc/self/auxv")
	size := strconv.IntSize / 8
	word := func(b []byte) uint64 {
		if size == 8 {
			return binary.NativeEndian.Uint64(b)
		}
		return uint64(binary.NativeEndian.Uint32(b))
	}
	for len(data) >= 2*size {
		if word(data) == 17 { // AT_CLKTCK
			if value := word(data[size:]); value > 0 {
				return float64(value)
			}
		}
		data = data[2*size:]
	}
	return 100 // Linux USER_HZ on Mira's amd64 and arm64 targets.
}

func linuxProcessLine(pid int, stat string, uptime, totalBytes, ticks float64) (string, string) {
	start, end := strings.IndexByte(stat, '('), strings.LastIndexByte(stat, ')')
	if start < 0 || end <= start {
		return "", ""
	}
	fields := strings.Fields(stat[end+1:])
	if len(fields) < 22 {
		return "", ""
	}
	// fields[0] is /proc/PID/stat field 3 (state), after the parenthesized comm.
	num := func(i int) float64 {
		n, _ := strconv.ParseFloat(fields[i], 64)
		return n
	}
	state := fields[0]
	if nice := num(16); nice < 0 {
		state += "<"
	} else if nice > 0 {
		state += "N"
	}
	if int(num(3)) == pid {
		state += "s"
	}
	if num(17) > 1 {
		state += "l"
	}
	if num(5) > 0 && fields[2] == fields[5] {
		state += "+"
	}
	elapsed := max(0, uptime-num(19)/ticks)
	cpu, mem := 0.0, 0.0
	if elapsed > 0 {
		cpu = (num(11) + num(12)) * 100 / ticks / elapsed
	}
	if totalBytes > 0 {
		mem = num(21) * float64(os.Getpagesize()) * 100 / totalBytes
	}
	secs := int64(elapsed)
	age := fmt.Sprintf("%02d:%02d", secs/60%60, secs%60)
	if secs >= 3600 {
		age = fmt.Sprintf("%02d:%s", secs/3600%24, age)
	}
	if secs >= 86400 {
		age = fmt.Sprintf("%d-%s", secs/86400, age)
	}
	name := strings.NewReplacer("\n", " ", "\r", " ").Replace(stat[start+1 : end])
	return fmt.Sprintf("%7d %7s %-5s %4.1f %4.1f %11s %-15s ", pid, fields[1], state, cpu, mem, age, name), name
}
