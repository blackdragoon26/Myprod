package pool

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// Usage is what a node measures about itself.
type Usage struct {
	DiskPercent   float64
	MemoryPercent float64
	Load1         float64
}

// GuardResult has an empty Node when this machine is not a guarded node, so
// nothing was measured.
type GuardResult struct {
	Node     string
	Readings []string
	Warnings []string
}

// CheckGuard compares the usage of this machine with the limits of its node.
// It only reports. Freezing here would mark the node in the store without
// telling Nomad, and a short load peak would then block deployments.
func CheckGuard(cfg Config) (GuardResult, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return GuardResult{}, fmt.Errorf("read local addresses: %w", err)
	}
	return checkGuard(cfg, addrs, measureUsage)
}

func checkGuard(cfg Config, addrs []net.Addr, measure func() (Usage, error)) (GuardResult, error) {
	node, ok := localNode(cfg, addrs)
	if !ok || !node.Guard.Enabled {
		return GuardResult{}, nil
	}
	usage, err := measure()
	if err != nil {
		return GuardResult{}, fmt.Errorf("measure %s: %w", node.Name, err)
	}
	result := GuardResult{Node: node.Name}
	check := func(label string, used, limit float64, unit string) {
		if limit <= 0 {
			return
		}
		reading := fmt.Sprintf("%s %.1f%s (limit %g%s)", label, used, unit, limit, unit)
		result.Readings = append(result.Readings, reading)
		if used > limit {
			result.Warnings = append(result.Warnings, reading)
		}
	}
	check("disk", usage.DiskPercent, float64(node.Guard.MaxDiskPercent), "%")
	check("memory", usage.MemoryPercent, float64(node.Guard.MaxMemoryPercent), "%")
	check("load1", usage.Load1, node.Guard.MaxLoad1, "")
	return result, nil
}

// localNode finds the node whose overlay address belongs to this machine.
func localNode(cfg Config, addrs []net.Addr) (Node, bool) {
	for _, node := range cfg.Nodes {
		overlay := net.ParseIP(node.OverlayIP)
		if overlay == nil {
			continue
		}
		for _, addr := range addrs {
			if ipNet, ok := addr.(*net.IPNet); ok && ipNet.IP.Equal(overlay) {
				return node, true
			}
		}
	}
	return Node{}, false
}

func measureUsage() (Usage, error) {
	var usage Usage
	var fs syscall.Statfs_t
	if err := syscall.Statfs("/", &fs); err != nil {
		return usage, fmt.Errorf("read disk usage: %w", err)
	}
	// Same sum as df: blocks reserved for root count as neither used nor free.
	used := float64(fs.Blocks - fs.Bfree)
	if total := used + float64(fs.Bavail); total > 0 {
		usage.DiskPercent = used / total * 100
	}
	meminfo, err := os.Open("/proc/meminfo")
	if err != nil {
		return usage, err
	}
	defer meminfo.Close()
	if usage.MemoryPercent, err = memoryPercent(meminfo); err != nil {
		return usage, err
	}
	loadavg, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return usage, err
	}
	usage.Load1, err = parseLoad1(string(loadavg))
	return usage, err
}

func memoryPercent(meminfo io.Reader) (float64, error) {
	values := map[string]float64{}
	scanner := bufio.NewScanner(meminfo)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 {
			continue
		}
		if kb, err := strconv.ParseFloat(fields[1], 64); err == nil {
			values[strings.TrimSuffix(fields[0], ":")] = kb
		}
	}
	if err := scanner.Err(); err != nil {
		return 0, err
	}
	total := values["MemTotal"]
	available, ok := values["MemAvailable"]
	if total <= 0 || !ok {
		return 0, errors.New("/proc/meminfo has no MemTotal or MemAvailable")
	}
	return (total - available) / total * 100, nil
}

func parseLoad1(loadavg string) (float64, error) {
	fields := strings.Fields(loadavg)
	if len(fields) == 0 {
		return 0, errors.New("/proc/loadavg is empty")
	}
	return strconv.ParseFloat(fields[0], 64)
}
