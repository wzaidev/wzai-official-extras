package state

import (
	"context"
	"io/fs"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/process"

	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ykit"
)

// Version info mirrored in the copyright footer.
const (
	PluginName      = "yenai"
	PluginVersion   = "1.0.0"
	UpstreamName    = "Yenai-Plugin"
	UpstreamVersion = "2.1.1"
)

// Engine implements the status panel, monitor page and "#原图" commands.
type Engine struct {
	rt     *ykit.Runtime
	host   *ykit.HostClient
	assets *assets
	mon    *Monitor

	mu        sync.RWMutex
	cfg       StateConfig
	started   bool
	stopped   bool
	startedAt time.Time

	psCache       *ykit.Cache
	bgCache       *ykit.Cache
	contactsCache *ykit.Cache
	avatarCache   *ykit.Cache

	orig *origCache

	cpuOnce        sync.Once
	cpuModel       string
	cpuCoreDetails string

	runtimeMu       sync.Mutex
	runtimeInfoVal  *ykit.RuntimeInfo
	runtimeInfoAt   time.Time
	runtimeInfoFail time.Time

	sessionMu   sync.Mutex
	sessionBusy map[string]bool
}

// NewEngine builds an Engine over the shared runtime and embedded resources
// (fsys is rooted at the resources directory: "state/..." and "common/...").
func NewEngine(rt *ykit.Runtime, fsys fs.FS) *Engine {
	if rt == nil {
		rt = ykit.NewRuntime(ykit.NewHostClient())
	}
	cfg := DefaultStateConfig()
	e := &Engine{
		rt:            rt,
		host:          rt.Host,
		assets:        newAssets(fsys),
		cfg:           cfg,
		startedAt:     time.Now(),
		mon:           NewMonitor(cfg.Monitor, rt.Host),
		psCache:       ykit.NewCache(32),
		bgCache:       ykit.NewCache(32),
		contactsCache: ykit.NewCache(128),
		avatarCache:   ykit.NewCache(64),
		orig:          newOrigCache(64, 2*time.Hour),
		sessionBusy:   map[string]bool{},
	}
	return e
}

// Start launches the background monitor ticker (when monitor.open is true).
func (e *Engine) Start() {
	e.mu.Lock()
	if e.stopped {
		e.mu.Unlock()
		return
	}
	e.started = true
	e.mu.Unlock()
	e.mon.Start()
}

// Shutdown stops the monitor ticker. It is safe to call multiple times.
func (e *Engine) Shutdown() {
	e.mu.Lock()
	if e.stopped {
		e.mu.Unlock()
		return
	}
	e.stopped = true
	e.started = false
	e.mu.Unlock()
	e.mon.Stop()
}

// UpdateConfig replaces the parsed state config and reconfigures the monitor.
func (e *Engine) UpdateConfig(cfg StateConfig) {
	e.mu.Lock()
	e.cfg = cfg
	e.mu.Unlock()
	if e.mon != nil {
		e.mon.Reconfigure(cfg.Monitor)
	}
}

// Config returns the current parsed state config.
func (e *Engine) Config() StateConfig {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.cfg
}

// Monitor exposes the monitor for tests / diagnostics.
func (e *Engine) Monitor() *Monitor { return e.mon }

// Host exposes the shared host client.
func (e *Engine) Host() *ykit.HostClient { return e.host }

func (e *Engine) logDebug(msg string) {
	if e.host != nil {
		e.host.Log("debug", msg)
	}
}

func (e *Engine) logWarn(msg string) {
	if e.host != nil {
		e.host.Log("warn", msg)
	}
}

func (e *Engine) logError(msg string) {
	if e.host != nil {
		e.host.Log("error", msg)
	}
}

// runtimeInfo returns host.runtimeInfo with a short failure cache so a host
// without runtimeInfo support never slows down every render.
func (e *Engine) runtimeInfo() *ykit.RuntimeInfo {
	e.runtimeMu.Lock()
	defer e.runtimeMu.Unlock()
	now := time.Now()
	if e.runtimeInfoVal != nil && now.Sub(e.runtimeInfoAt) < 3*time.Second {
		return e.runtimeInfoVal
	}
	if !e.runtimeInfoFail.IsZero() && now.Sub(e.runtimeInfoFail) < 3*time.Second {
		return e.runtimeInfoVal
	}
	if e.host == nil {
		e.runtimeInfoFail = now
		return e.runtimeInfoVal
	}
	info, err := e.host.RuntimeInfoTimeout(2 * time.Second)
	if err != nil {
		e.runtimeInfoFail = now
		return e.runtimeInfoVal
	}
	e.runtimeInfoVal = info
	e.runtimeInfoAt = now
	e.runtimeInfoFail = time.Time{}
	return info
}

// debugTracker measures module collection durations for "#状态debug".
type debugTracker struct {
	mu      sync.Mutex
	modules []DebugModuleTiming
}

func (d *debugTracker) measure(name string, fn func()) {
	start := time.Now()
	defer func() {
		if rec := recover(); rec != nil {
			// A failing module must never take down the whole status render.
		}
		d.mu.Lock()
		d.modules = append(d.modules, DebugModuleTiming{Name: name, MS: float64(time.Since(start).Microseconds()) / 1000.0})
		d.mu.Unlock()
	}()
	fn()
}

func (d *debugTracker) snapshot() []DebugModuleTiming {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]DebugModuleTiming, len(d.modules))
	copy(out, d.modules)
	sort.SliceStable(out, func(i, j int) bool { return out[i].MS > out[j].MS })
	return out
}

// collect gathers all status page data. Modules run in parallel and are
// isolated with panic recovery.
func (e *Engine) collect(_ context.Context, ev *ykit.Event, isPro, isDebug bool) *PanelData {
	start := time.Now()
	userBefore, sysBefore := ownCPUTimes()
	rssBefore := ownRSS()

	cfg := e.Config()
	data := &PanelData{
		Style:     cfg.Style,
		ConfigMap: cfg.JSConfig(),
		IsPro:     isPro,
		IsDebug:   isDebug,
		Time:      time.Now().Format("2006-01-02 15:04:05"),
		ChartData: newChartData(),
	}
	tracker := &debugTracker{}

	// Make sure the monitor has a reasonably fresh sample when enabled.
	if cfg.Monitor.Open {
		e.mon.EnsureFresh()
	}
	snap := e.mon.Snapshot()

	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()
		tracker.measure("Style", func() {
			data.Background = e.resolveBackground(cfg.Style)
		})
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		tracker.measure("OtherInfo", func() {
			data.OtherInfo = e.collectOtherInfo()
		})
		tracker.measure("Copyright", func() {
			data.Copyright = e.copyrightHTML()
		})
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		data.VisualData = e.collectResources(cfg, snap, tracker)
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		tracker.measure("FastFetch", func() {
			data.FastFetch = e.collectFastFetch(cfg, isPro)
		})
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		tracker.measure("FsSize", func() {
			data.Disks = e.collectDisks(cfg, snap, tracker)
		})
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		tracker.measure("NetworkTest", func() {
			data.Network = e.collectNetworkView(cfg, snap, isPro)
		})
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		tracker.measure("BotState", func() {
			data.BotStatusList = e.collectBots(ev, cfg, isPro)
		})
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		tracker.measure("Redis", func() {
			data.Redis = e.collectRedis(cfg, isPro)
		})
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		tracker.measure("ProcessLoad", func() {
			data.ProcessLoad = collectProcesses(cfg.ProcessLoad, isPro)
		})
	}()

	wg.Wait()

	chart := snap.Chart
	data.ChartData = chart
	data.HasChart = !cfg.ClosedChart && ShowEnabled(cfg.ChartsCfg.Show, isPro) &&
		(len(chart.Network.Upload) > 0 || len(chart.Network.Download) > 0)

	userAfter, sysAfter := ownCPUTimes()
	rssAfter := ownRSS()
	data.Debug = &DebugReport{
		TotalMS:   float64(time.Since(start).Microseconds()) / 1000.0,
		Modules:   tracker.snapshot(),
		CPUUserMS: (userAfter - userBefore) * 1000.0,
		CPUSysMS:  (sysAfter - sysBefore) * 1000.0,
		RSSBytes:  rssAfter,
		RSSDelta:  rssAfter - rssBefore,
	}
	return data
}

// collectNetworkView builds network speed + website test rows.
func (e *Engine) collectNetworkView(cfg StateConfig, snap MonitorSnapshot, isPro bool) NetworkView {
	var view NetworkView
	if n := snap.Network; n != nil && n.Valid {
		view.Speed = &NetworkSpeedView{
			Iface: n.Iface,
			Speed: SpeedView{
				Upload:   FileSizeParts(n.TxSec, false, true),
				Download: FileSizeParts(n.RxSec, false, true),
			},
			Traffic: &TrafficView{
				Upload:   FileSizeParts(float64(n.TxBytes), true, true),
				Download: FileSizeParts(float64(n.RxBytes), true, true),
			},
		}
	}
	view.PSTest = e.networkTests(cfg.PSTestSites, isPro)
	return view
}

func ownRSS() int64 {
	if p, err := process.NewProcess(int32(os.Getpid())); err == nil {
		if mi, err := p.MemoryInfo(); err == nil && mi != nil && mi.RSS > 0 {
			return int64(mi.RSS)
		}
	}
	return readGoSys()
}

func ownCPUTimes() (user, sys float64) {
	if p, err := process.NewProcess(int32(os.Getpid())); err == nil {
		if t, err := p.Times(); err == nil && t != nil {
			return t.User, t.System
		}
	}
	return 0, 0
}
