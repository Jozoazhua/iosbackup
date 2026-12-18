package app

import (
	"strconv"
	"testing"
	"time"
)

func TestPerformanceCountersAndBuckets(t *testing.T) {
	m := newBackupMeter(&device{})
	start := m.started.Add(time.Second)
	m.startCommand(start, "auto")
	a := backupActivity{meter: m}
	a.observe("IOSBK_ACTIVITY 1 waiting_device 0 0 1", "STDERR", start)
	for i := 1; i <= 800; i++ {
		a.observe("IOSBK_ACTIVITY "+strconv.Itoa(i+4)+" receiving "+strconv.Itoa(i)+" 3 1", "STDERR", start.Add(time.Duration(i)*10*time.Second))
	}
	m.endCommand(start.Add(8010 * time.Second))
	p := m.finish(start.Add(8011 * time.Second))
	var n int64
	for _, b := range p.Samples {
		n += b
	}
	if !p.Metered || p.Peak != 1 || p.Received != 800 || p.Sent != 3 || n != 800 || len(p.Samples) > 240 || p.Phases["waiting_device"] != 10000 || p.PrepareMS != 1000 || p.TotalMS != 8012000 {
		t.Fatal(p)
	}
}
func TestLegacyPerformanceUnknownBytes(t *testing.T) {
	m := newBackupMeter(&device{})
	m.startCommand(m.started, "full")
	m.observe(m.started, "receiving", nil)
	m.endCommand(m.started.Add(time.Second))
	if m.Metered || len(m.Samples) != 0 || m.DeviceMS != 1000 {
		t.Fatal(m)
	}
}
