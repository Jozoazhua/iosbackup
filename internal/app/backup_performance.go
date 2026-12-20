package app

import (
	"strconv"
	"time"

	"iosbackup/internal/backupstore"
)

// 报告随任务摘要保存，不依赖可能被裁剪的事件队列。
type backupPerformance struct {
	Encryption    string           `json:"encryption,omitempty"`
	Peak          int64            `json:"peak_10s_bytes"`
	Connection    string           `json:"connection"`
	Effective     string           `json:"effective"`
	TotalMS       int64            `json:"total_ms"`
	PrepareMS     int64            `json:"prepare_ms"`
	DeviceMS      int64            `json:"device_ms"`
	CheckMS       int64            `json:"check_ms"`
	HistoryMS     int64            `json:"history_ms"`
	Phases        map[string]int64 `json:"phases_ms,omitempty"`
	Metered       bool             `json:"metered"`
	Received      int64            `json:"received"`
	Sent          int64            `json:"sent"`
	Messages      int64            `json:"messages"`
	BucketSeconds int64            `json:"bucket_seconds"`
	Samples       []int64          `json:"samples,omitempty"`
	Cloned        int64            `json:"cloned_bytes"`
	Reused        int64            `json:"reused_bytes,omitempty"`
	Copied        int64            `json:"copied_bytes"`
}

// 准备、命令读取、收尾依次独占。命令结束后等待读取协程退出再发布。
type backupMeter struct {
	backupPerformance
	started, command, since time.Time
	peakIndex, peakBytes    int64
	phase                   string
	phases                  map[string]time.Duration
}

func newBackupMeter(d *device) *backupMeter {
	m := &backupMeter{started: time.Now()}
	m.Connection = "USB"
	if d.remoteConnection {
		m.Connection = "Remote USB"
	} else if isNetworkConnection(d.Connection) {
		m.Connection = "Wi-Fi"
	}
	m.BucketSeconds = 10
	return m
}

func (m *backupMeter) copyProgress(r backupstore.CopyReport) {
	switch r.Phase {
	case "completed", "failed", "cancelled":
		m.Cloned += r.ClonedBytes
		m.Reused += r.ReusedBytes
		m.Copied += r.Bytes - r.ClonedBytes - r.ReusedBytes
	}
}

func (m *backupMeter) startCommand(at time.Time, mode string) {
	if m == nil {
		return
	}
	m.PrepareMS = at.Sub(m.started).Milliseconds()
	m.command, m.since, m.Effective = at, at, mode
	m.phases = make(map[string]time.Duration)
}

// 每个桶记录接收字节，空闲区间补零。超过 240 桶后成对合并，保留总量。
func (m *backupMeter) sample(at time.Time, delta int64) {
	elapsed := max(int64(0), at.Sub(m.command).Nanoseconds()-1)
	if idx := elapsed / int64(10*time.Second); idx != m.peakIndex {
		m.peakIndex, m.peakBytes = idx, 0
	}
	m.peakBytes += delta
	m.Peak = max(m.Peak, m.peakBytes)
	for {
		index := elapsed / (m.BucketSeconds * int64(time.Second))
		if index < 240 {
			for int64(len(m.Samples)) <= index {
				m.Samples = append(m.Samples, 0)
			}
			m.Samples[index] += delta
			return
		}
		n := (len(m.Samples) + 1) / 2
		for i := 0; i < n; i++ {
			v := m.Samples[2*i]
			if 2*i+1 < len(m.Samples) {
				v += m.Samples[2*i+1]
			}
			m.Samples[i] = v
		}
		m.Samples = m.Samples[:n]
		m.BucketSeconds *= 2
	}
}

func (m *backupMeter) observe(at time.Time, phase string, counters []string) {
	if m == nil || m.command.IsZero() || at.Before(m.since) {
		return
	}
	if m.phase != "" {
		m.phases[m.phase] += at.Sub(m.since)
	}
	m.phase, m.since = phase, at
	// 旧工具共用一个序号，不能据此推断传输量。
	if len(counters) != 3 {
		return
	}
	rx, e1 := strconv.ParseInt(counters[0], 10, 64)
	tx, e2 := strconv.ParseInt(counters[1], 10, 64)
	messages, e3 := strconv.ParseInt(counters[2], 10, 64)
	if e1 != nil || e2 != nil || e3 != nil || rx < m.Received || tx < m.Sent || messages < m.Messages {
		return
	}
	m.sample(at, rx-m.Received)
	m.Received, m.Sent, m.Messages, m.Metered = rx, tx, messages, true
}

func (m *backupMeter) endCommand(at time.Time) {
	if m == nil {
		return
	}
	m.DeviceMS = at.Sub(m.command).Milliseconds()
	m.observe(at, "", nil)
	if m.Metered {
		m.sample(at, 0)
	}
	m.Phases = make(map[string]int64)
	for k, v := range m.phases {
		m.Phases[k] = v.Milliseconds()
	}
}

func (m *backupMeter) finish(at time.Time) *backupPerformance {
	m.TotalMS = at.Sub(m.started).Milliseconds()
	if m.command.IsZero() {
		m.PrepareMS = m.TotalMS
	}
	return &m.backupPerformance
}

func (s *backupJobStore) savePerformance(id string, report *backupPerformance) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.records[id]; r != nil && !s.closed {
		r.Summary.Performance = report
		s.changedUnsafe(r)
	}
}
