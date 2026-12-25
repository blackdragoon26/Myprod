package pool

import (
	"errors"
	"net"
	"strings"
	"testing"
)

func guardFixture(limits Guard) (Config, []net.Addr) {
	cfg := Config{Nodes: []Node{
		{Name: "oracle-main", Role: "control-plane", OverlayIP: "10.44.0.1", Guard: limits},
		{Name: "worker-1", Role: "worker", OverlayIP: "10.44.0.2", Guard: limits},
	}}
	return cfg, []net.Addr{
		&net.IPNet{IP: net.ParseIP("127.0.0.1"), Mask: net.CIDRMask(8, 32)},
		&net.IPNet{IP: net.ParseIP("10.44.0.1"), Mask: net.CIDRMask(24, 32)},
	}
}

func TestCheckGuardComparesUsageWithLimits(t *testing.T) {
	cfg, addrs := guardFixture(Guard{Enabled: true, MaxDiskPercent: 80, MaxMemoryPercent: 85, MaxLoad1: 3.5})
	for _, tc := range []struct {
		name  string
		usage Usage
		want  string
	}{
		{"below every limit", Usage{50, 60, 1}, ""},
		{"exactly at the limits", Usage{80, 85, 3.5}, ""},
		{"disk", Usage{80.5, 60, 1}, "disk 80.5% (limit 80%)"},
		{"memory", Usage{50, 91.2, 1}, "memory 91.2% (limit 85%)"},
		{"load", Usage{50, 60, 4.25}, "load1 4.2 (limit 3.5)"},
		{"all", Usage{90, 90, 9}, "disk 90.0% (limit 80%); memory 90.0% (limit 85%); load1 9.0 (limit 3.5)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := checkGuard(cfg, addrs, func() (Usage, error) { return tc.usage, nil })
			if err != nil || got.Node != "oracle-main" || len(got.Readings) != 3 || strings.Join(got.Warnings, "; ") != tc.want {
				t.Fatalf("result = %#v, err = %v", got, err)
			}
		})
	}
}

func TestCheckGuardSaysWhenNothingWasMeasured(t *testing.T) {
	never := func() (Usage, error) {
		t.Fatal("must not measure a machine that is not the node")
		return Usage{}, nil
	}
	cfg, addrs := guardFixture(Guard{Enabled: true, MaxMemoryPercent: 1})
	if got, err := checkGuard(cfg, addrs[:1], never); err != nil || got.Node != "" {
		t.Fatalf("operator laptop: %#v, %v", got, err)
	}
	cfg, addrs = guardFixture(Guard{MaxMemoryPercent: 1})
	if got, err := checkGuard(cfg, addrs, never); err != nil || got.Node != "" {
		t.Fatalf("guard disabled: %#v, %v", got, err)
	}
}

func TestCheckGuardReportsFailedMeasurement(t *testing.T) {
	cfg, addrs := guardFixture(Guard{Enabled: true, MaxMemoryPercent: 85})
	if _, err := checkGuard(cfg, addrs, func() (Usage, error) { return Usage{}, errors.New("no /proc") }); err == nil {
		t.Fatal("a failed measurement must not look like ok")
	}
}

func TestParseProcFiles(t *testing.T) {
	got, err := memoryPercent(strings.NewReader("MemTotal:       24000 kB\nMemFree:         1000 kB\nMemAvailable:    6000 kB\n"))
	if err != nil || got != 75 {
		t.Fatalf("memory = %v, %v", got, err)
	}
	if _, err := memoryPercent(strings.NewReader("MemTotal: 24000 kB\n")); err == nil {
		t.Fatal("missing MemAvailable must fail")
	}
	if got, err := parseLoad1("1.25 0.80 0.60 2/512 4242\n"); err != nil || got != 1.25 {
		t.Fatalf("load1 = %v, %v", got, err)
	}
	if _, err := parseLoad1(""); err == nil {
		t.Fatal("empty loadavg must fail")
	}
}
