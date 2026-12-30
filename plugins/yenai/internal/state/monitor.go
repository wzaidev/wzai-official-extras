package state

import (
	"math"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/mem"
	"github.com/shirou/gopsutil/v4/net"

	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ykit"
)

// ChartPoint is one [timestamp_ms, value] history sample.
type ChartPoint [2]float64

// NetworkSeries is the ECharts network history (upload = tx, download = rx).
type NetworkSeries struct {
	Upload   []ChartPoint `json:"upload"`
	Download []ChartPoint `json:"download"`
}

// DiskIOSeries is the ECharts disk IO history.
type DiskIOSeries struct {
	ReadSpeed  []ChartPoint `json:"readSpeed"`
	WriteSpeed []ChartPoint `json:"writeSpeed"`
}

// ChartData matches chartData in model/State/Monitor.js.
type ChartData struct {
	Network NetworkSeries `json:"network"`
	DisksIO DiskIOSeries  `json:"disksIO"`
	CPU     []ChartPoint  `json:"cpu"`
	RAM     []ChartPoint  `json:"ram"`
}

func newChartData() ChartData {
	return ChartData{
		Network: NetworkSeries{Upload: []ChartPoint{}, Download: []ChartPoint{}},
		DisksIO: DiskIOSeries{ReadSpeed: []ChartPoint{}, WriteSpeed: []ChartPoint{}},
		CPU:     []ChartPoint{},
		RAM:     []ChartPoint{},
	}
}

// NetSample is the latest network reading.
type NetSample struct {
	Iface   string
	RxSec   float64
	TxSec   float64
	RxBytes uint64
	TxBytes uint64
	Valid   bool
}

// DiskSample is the latest disk IO reading.
type DiskSample struct {
	ReadSec    float64
	WriteSec   float64
	ReadBytes  uint64
	WriteBytes uint64
	Valid      bool
}

// MonitorSnapshot is a consistent copy of the latest monitor values.
type MonitorSnapshot struct {
	Network    *NetSample
	Disk       *DiskSample
	CPUPercent float64
	CPUValid   bool
	RAMActive  uint64
	Chart      ChartData
	LastSample time.Time
}

// Monitor samples CPU / RAM / network / disk IO in the background (when
// monitor.open is true) and keeps bounded history for ECharts.
type Monitor struct {
	host *ykit.HostClient

	mu         sync.Mutex
	cfg        MonitorConfig
	net        *NetSample
	disk       *DiskSample
	cpu        float64
	cpuValid   bool
	ramActive  uint64
	lastSample time.Time
	chart      ChartData

	lifeMu  sync.Mutex
	running bool
	stop    chan struct{}
	done    chan struct{}

	sampleMu   sync.Mutex
	prevCPU    *cpu.TimesStat
	prevNet    *netDelta
	prevDisk   *diskDelta
	netWarned  bool
	diskWarned bool
}

type netDelta struct {
	rx, tx uint64
	at     time.Time
}

type diskDelta struct {
	read, write uint64
	at          time.Time
}

// NewMonitor creates a Monitor for the given config. Call Start to launch the
// background ticker.
func NewMonitor(cfg MonitorConfig, host *ykit.HostClient) *Monitor {
	return &Monitor{
		host:  host,
		cfg:   cfg,
		chart: newChartData(),
	}
}

// Config returns the current monitor config.
func (m *Monitor) Config() MonitorConfig {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cfg
}

// Reconfigure applies a new monitor config, restarting the ticker when the
// open flag, interval or interface changed.
func (m *Monitor) Reconfigure(cfg MonitorConfig) {
	if m == nil {
		return
	}
	old := m.Config()
	m.mu.Lock()
	m.cfg = cfg
	m.mu.Unlock()
	needRestart := old.Interval != cfg.Interval || old.NetworkInterface != cfg.NetworkInterface
	wasOpen := old.Open
	if needRestart && m.IsRunning() {
		m.Stop()
		m.Start()
		return
	}
	if wasOpen && !cfg.Open {
		m.Stop()
	} else if !wasOpen && cfg.Open {
		m.Start()
	}
}

// IsRunning reports whether the ticker goroutine is active.
func (m *Monitor) IsRunning() bool {
	if m == nil {
		return false
	}
	m.lifeMu.Lock()
	defer m.lifeMu.Unlock()
	return m.running
}

// Start launches the background ticker if cfg.Open is true. It is idempotent.
func (m *Monitor) Start() {
	if m == nil {
		return
	}
	m.lifeMu.Lock()
	defer m.lifeMu.Unlock()
	if m.running {
		return
	}
	cfg := m.Config()
	if !cfg.Open {
		return
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	m.stop = stop
	m.done = done
	m.running = true
	go m.loop(cfg, stop, done)
}

func (m *Monitor) loop(cfg MonitorConfig, stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	interval := cfg.Interval
	if interval < 500*time.Millisecond {
		interval = 500 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	// Immediate first sample (matches Monitor.init -> await sample()).
	m.EnsureFresh()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			m.EnsureFresh()
		}
	}
}

// Stop terminates the background ticker if running and waits for it to exit.
func (m *Monitor) Stop() {
	if m == nil {
		return
	}
	m.lifeMu.Lock()
	if !m.running {
		m.lifeMu.Unlock()
		return
	}
	stop, done := m.stop, m.done
	m.running = false
	m.stop = nil
	m.done = nil
	m.lifeMu.Unlock()
	select {
	case <-stop:
	default:
		close(stop)
	}
	<-done
}

// Sample forces a fresh sample synchronously.
func (m *Monitor) Sample() {
	if m == nil {
		return
	}
	m.sampleMu.Lock()
	m.sampleLocked()
	m.sampleMu.Unlock()
}

// EnsureFresh samples when monitor.open is true and the last sample is older
// than the freshness window (interval capped at 10s).
func (m *Monitor) EnsureFresh() {
	if m == nil {
		return
	}
	if !m.Config().Open {
		return
	}
	m.sampleMu.Lock()
	defer m.sampleMu.Unlock()
	cfg := m.Config()
	staleAfter := cfg.Interval
	if staleAfter <= 0 || staleAfter > 10*time.Second {
		staleAfter = 10 * time.Second
	}
	m.mu.Lock()
	last := m.lastSample
	m.mu.Unlock()
	if !last.IsZero() && time.Since(last) < staleAfter {
		return
	}
	m.sampleLocked()
}

func (m *Monitor) sampleLocked() {
	cfg := m.Config()
	now := time.Now()

	// CPU: derive load from cpu.Times delta; on the very first sample use a
	// short blocking cpu.Percent so the value is real immediately.
	load := 0.0
	cpuValid := false
	if times, err := cpu.Times(false); err == nil && len(times) > 0 {
		cur := times[0]
		if m.prevCPU != nil {
			totalDelta := cur.Total() - m.prevCPU.Total()
			idleDelta := (cur.Idle + cur.Iowait) - (m.prevCPU.Idle + m.prevCPU.Iowait)
			if totalDelta > 0 {
				load = (totalDelta - idleDelta) / totalDelta * 100
				cpuValid = true
			}
		}
		m.prevCPU = &cur
	}
	if !cpuValid {
		if pcts, err := cpu.Percent(120*time.Millisecond, false); err == nil && len(pcts) > 0 && !math.IsNaN(pcts[0]) {
			load = pcts[0]
			cpuValid = true
		}
	}
	if load < 0 {
		load = 0
	}
	if load > 100 {
		load = 100
	}

	// RAM active (fallback used).
	ramActive := uint64(0)
	if vm, err := mem.VirtualMemory(); err == nil && vm != nil {
		if vm.Active > 0 {
			ramActive = vm.Active
		} else {
			ramActive = vm.Used
		}
	}

	// Network counters.
	netSample := m.sampleNetworkLocked(cfg, now)

	// Disk IO counters.
	diskSample := m.sampleDiskLocked(now)

	m.record(now, netSample, diskSample, load, cpuValid, ramActive, cfg.SaveNumber)
}

func (m *Monitor) sampleNetworkLocked(cfg MonitorConfig, now time.Time) *NetSample {
	counters, err := net.IOCounters(true)
	if err != nil || len(counters) == 0 {
		return nil
	}
	var rx, tx uint64
	iface := ""
	if want := strings.TrimSpace(cfg.NetworkInterface); want != "" {
		found := false
		for _, c := range counters {
			if strings.EqualFold(strings.TrimSpace(c.Name), want) {
				rx, tx = c.BytesRecv, c.BytesSent
				iface = want
				found = true
				break
			}
		}
		if !found {
			if !m.netWarned && m.host != nil {
				m.host.Log("debug", "[Monitor] 找不到监控网卡 "+want+"，使用系统默认网卡")
				m.netWarned = true
			}
			cfg.NetworkInterface = ""
		}
	}
	if iface == "" {
		for _, c := range counters {
			n := strings.ToLower(strings.TrimSpace(c.Name))
			if n == "lo" || n == "lo0" || strings.Contains(n, "loopback") {
				continue
			}
			rx += c.BytesRecv
			tx += c.BytesSent
		}
		iface = "全部网卡"
	}
	s := &NetSample{Iface: iface, RxBytes: rx, TxBytes: tx, Valid: true}
	if prev := m.prevNet; prev != nil {
		dt := now.Sub(prev.at).Seconds()
		if dt > 0 {
			if rx >= prev.rx {
				s.RxSec = float64(rx-prev.rx) / dt
			}
			if tx >= prev.tx {
				s.TxSec = float64(tx-prev.tx) / dt
			}
		}
	}
	m.prevNet = &netDelta{rx: rx, tx: tx, at: now}
	return s
}

func (m *Monitor) sampleDiskLocked(now time.Time) *DiskSample {
	counters, err := disk.IOCounters()
	if err != nil || len(counters) == 0 {
		return nil
	}
	var read, write uint64
	for _, c := range counters {
		read += c.ReadBytes
		write += c.WriteBytes
	}
	s := &DiskSample{ReadBytes: read, WriteBytes: write, Valid: true}
	if prev := m.prevDisk; prev != nil {
		dt := now.Sub(prev.at).Seconds()
		if dt > 0 {
			if read >= prev.read {
				s.ReadSec = float64(read-prev.read) / dt
			}
			if write >= prev.write {
				s.WriteSec = float64(write-prev.write) / dt
			}
		}
	}
	m.prevDisk = &diskDelta{read: read, write: write, at: now}
	return s
}

// record stores a sample and appends history points. It is separated from
// sampleLocked so tests can feed deterministic samples.
func (m *Monitor) record(now time.Time, netSample *NetSample, diskSample *DiskSample, cpuLoad float64, cpuValid bool, ramActive uint64, maxLen int) {
	if maxLen < 1 {
		maxLen = 1
	}
	ts := float64(now.UnixMilli())
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastSample = now
	if cpuValid && !math.IsNaN(cpuLoad) && cpuLoad >= 0 && cpuLoad <= 100 {
		m.cpu = cpuLoad
		m.cpuValid = true
		appendPoint(&m.chart.CPU, ChartPoint{ts, cpuLoad}, maxLen)
	}
	if ramActive > 0 {
		m.ramActive = ramActive
		appendPoint(&m.chart.RAM, ChartPoint{ts, float64(ramActive)}, maxLen)
	}
	if netSample != nil && netSample.Valid {
		cp := *netSample
		m.net = &cp
		appendPoint(&m.chart.Network.Upload, ChartPoint{ts, netSample.TxSec}, maxLen)
		appendPoint(&m.chart.Network.Download, ChartPoint{ts, netSample.RxSec}, maxLen)
	} else {
		m.net = nil
	}
	if diskSample != nil && diskSample.Valid {
		cp := *diskSample
		m.disk = &cp
		appendPoint(&m.chart.DisksIO.WriteSpeed, ChartPoint{ts, diskSample.WriteSec}, maxLen)
		appendPoint(&m.chart.DisksIO.ReadSpeed, ChartPoint{ts, diskSample.ReadSec}, maxLen)
	} else {
		m.disk = nil
	}
}

func appendPoint(list *[]ChartPoint, p ChartPoint, maxLen int) {
	if len(*list) >= maxLen {
		*list = (*list)[len(*list)-maxLen+1:]
	}
	*list = append(*list, p)
}

// Snapshot returns a deep copy of the latest monitor state.
func (m *Monitor) Snapshot() MonitorSnapshot {
	if m == nil {
		return MonitorSnapshot{Chart: newChartData()}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := MonitorSnapshot{
		CPUPercent: m.cpu,
		CPUValid:   m.cpuValid,
		RAMActive:  m.ramActive,
		Chart:      copyChartData(m.chart),
		LastSample: m.lastSample,
	}
	if m.net != nil {
		cp := *m.net
		out.Network = &cp
	}
	if m.disk != nil {
		cp := *m.disk
		out.Disk = &cp
	}
	return out
}

// ChartSnapshot returns a deep copy of the chart history.
func (m *Monitor) ChartSnapshot() ChartData {
	return m.Snapshot().Chart
}

func copyPoints(p []ChartPoint) []ChartPoint {
	out := make([]ChartPoint, len(p))
	copy(out, p)
	return out
}

func copyChartData(c ChartData) ChartData {
	out := newChartData()
	out.Network.Upload = copyPoints(c.Network.Upload)
	out.Network.Download = copyPoints(c.Network.Download)
	out.DisksIO.ReadSpeed = copyPoints(c.DisksIO.ReadSpeed)
	out.DisksIO.WriteSpeed = copyPoints(c.DisksIO.WriteSpeed)
	out.CPU = copyPoints(c.CPU)
	out.RAM = copyPoints(c.RAM)
	return out
}
