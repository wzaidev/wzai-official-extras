package state

import (
	"fmt"
	"html/template"
	"math"
	"os"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/mem"
)

func readGoSys() int64 {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return int64(ms.Sys)
}

var (
	reBrandR    = regexp.MustCompile(`(?i)\(R\)|\(TM\)`)
	reBrandAt   = regexp.MustCompile(`(?i)\s+CPU\s+@\s+[\d.]+\s*GHz.*$`)
	reBrandCore = regexp.MustCompile(`(?i)\s+\d+-Core\s+Processor$`)
	reBrandProc = regexp.MustCompile(`(?i)\s+Processor$`)
	windowsPath = regexp.MustCompile(`^[A-Za-z]:`)
)

func cleanCPUBrand(brand string) string {
	s := reBrandR.ReplaceAllString(brand, "")
	s = reBrandAt.ReplaceAllString(s, "")
	s = reBrandCore.ReplaceAllString(s, "")
	s = reBrandProc.ReplaceAllString(s, "")
	return strings.TrimSpace(s)
}

func vendorDisplay(vendorID, brand string) string {
	switch strings.ToLower(strings.TrimSpace(vendorID)) {
	case "genuineintel":
		return "Intel"
	case "authenticamd":
		return "AMD"
	case "arm":
		return "ARM"
	case "hygongenuine":
		return "Hygon"
	}
	lowerBrand := strings.ToLower(brand)
	switch {
	case strings.HasPrefix(lowerBrand, "intel"):
		return "Intel"
	case strings.HasPrefix(lowerBrand, "amd"):
		return "AMD"
	}
	return strings.TrimSpace(vendorID)
}

// cpuDetails ports formatCpuDetails from CPU.js (model cleaning and
// "N核 M线程 XGHz" details). Static info is cached once.
func (e *Engine) cpuDetails() (model, coreDetails string) {
	e.cpuOnce.Do(func() {
		infos, err := cpu.Info()
		if err != nil || len(infos) == 0 {
			return
		}
		info := infos[0]
		brand := strings.TrimSpace(info.ModelName)
		vendor := vendorDisplay(info.VendorID, brand)
		modelName := cleanCPUBrand(brand)
		modelWithout := modelName
		if vendor != "" && strings.HasPrefix(strings.ToLower(modelName), strings.ToLower(vendor)) {
			modelWithout = strings.TrimSpace(modelName[len(vendor):])
		}
		parts := make([]string, 0, 2)
		if vendor != "" {
			parts = append(parts, vendor)
		}
		if modelWithout != "" {
			parts = append(parts, modelWithout)
		}
		e.cpuModel = strings.Join(parts, " ")

		physical, _ := cpu.Counts(true)
		logical, _ := cpu.Counts(false)
		if physical <= 0 && info.Cores > 0 {
			physical = int(info.Cores)
		}
		coreParts := make([]string, 0, 3)
		if physical > 0 {
			coreParts = append(coreParts, fmt.Sprintf("%d核", physical))
		}
		if logical > 0 {
			coreParts = append(coreParts, fmt.Sprintf("%d线程", logical))
		}
		if ghz := formatGHz(info.Mhz); ghz != "" {
			coreParts = append(coreParts, ghz)
		}
		e.cpuCoreDetails = strings.Join(coreParts, " ")
	})
	return e.cpuModel, e.cpuCoreDetails
}

type rawCard struct {
	pct   float64
	inner string
	title string
	info  []ResourceInfo
}

func (e *Engine) buildResourceCard(kind string, snap MonitorSnapshot, cfg StateConfig) *rawCard {
	switch kind {
	case "CPU":
		load := 0.0
		valid := false
		if snap.CPUValid {
			load = snap.CPUPercent
			valid = true
		} else {
			if pcts, err := cpu.Percent(150*time.Millisecond, false); err == nil && len(pcts) > 0 && !math.IsNaN(pcts[0]) {
				load = pcts[0]
				valid = true
			}
		}
		if !valid {
			return nil
		}
		if load < 0 {
			load = 0
		}
		if load > 100 {
			load = 100
		}
		model, coreDetails := e.cpuDetails()
		info := make([]ResourceInfo, 0, 2)
		if model != "" {
			info = append(info, ResourceInfo{Title: "处理器型号", Value: model, Icon: "cpu-model.svg"})
		}
		if coreDetails != "" {
			info = append(info, ResourceInfo{Title: "核心 / 线程 / 频率", Value: coreDetails, Icon: "cpu-core.svg"})
		}
		return &rawCard{
			pct:   load / 100,
			inner: fmt.Sprintf("%d%%", int(math.Round(load))),
			title: "CPU",
			info:  info,
		}

	case "RAM":
		vm, err := mem.VirtualMemory()
		if err != nil || vm == nil || vm.Total == 0 {
			return nil
		}
		active := vm.Active
		if active == 0 {
			active = vm.Used
		}
		if math.IsNaN(float64(active)) || float64(active) > float64(vm.Total) {
			active = vm.Used
		}
		pct := float64(active) / float64(vm.Total)
		usedStr := FormatFileSize(float64(active))
		totalStr := FormatFileSize(float64(vm.Total))
		return &rawCard{
			pct:   pct,
			inner: fmt.Sprintf("%d%%", int(math.Round(pct*100))),
			title: "RAM",
			info: []ResourceInfo{
				{Title: "内存频率", Value: "", Icon: "ram-frequency.svg"},
				{Title: "内存用量", Value: usedStr + " / " + totalStr, Used: usedStr, Total: totalStr, Icon: "ram-usage.svg"},
			},
		}

	case "SWAP":
		sw, err := mem.SwapMemory()
		if err != nil || sw == nil || sw.Total == 0 {
			return nil
		}
		pct := float64(sw.Used) / float64(sw.Total)
		usedStr := FormatFileSize(float64(sw.Used))
		totalStr := FormatFileSize(float64(sw.Total))
		freeStr := FormatFileSize(float64(sw.Free))
		return &rawCard{
			pct:   pct,
			inner: fmt.Sprintf("%d%%", int(math.Round(pct*100))),
			title: "SWAP",
			info: []ResourceInfo{
				{Title: "可用空间", Value: freeStr, Icon: "swap-free.svg"},
				{Title: "交换空间用量", Value: usedStr + " / " + totalStr, Used: usedStr, Total: totalStr, Icon: "swap-usage.svg"},
			},
		}

	case "GPU":
		// Best effort: gopsutil has no portable GPU utilisation collector and
		// the plugin intentionally does not spawn nvidia-smi. Returning nil
		// hides the GPU card without blocking the render.
		return nil

	case "GO", "NODE":
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		rss := ownRSS()
		heapTotal := int64(ms.HeapSys)
		heapUsed := int64(ms.HeapAlloc)
		usedSys := uint64(0)
		if vm, err := mem.VirtualMemory(); err == nil && vm != nil {
			if vm.Used > 0 {
				usedSys = vm.Used
			} else if vm.Total > vm.Available {
				usedSys = vm.Total - vm.Available
			}
		}
		occupy := 0.0
		if usedSys > 0 {
			occupy = float64(rss) / float64(usedSys)
		}
		if math.IsNaN(occupy) || occupy < 0 {
			occupy = 0
		}
		if occupy > 1 {
			occupy = 1
		}
		return &rawCard{
			pct:   occupy,
			inner: fmt.Sprintf("%d%%", int(math.Round(occupy*100))),
			title: "Go",
			info: []ResourceInfo{
				{Title: "Go 版本", Value: runtime.Version(), Icon: "node-version.svg"},
				{
					Title: "进程内存（RSS / 堆总量 / 堆已用）",
					Value: FormatFileSize(float64(rss)) + " / " + FormatFileSize(float64(heapTotal)) + " / " + FormatFileSize(float64(heapUsed)),
					Icon:  "node-memory.svg",
				},
			},
		}
	}
	return nil
}

func (e *Engine) collectResources(cfg StateConfig, snap MonitorSnapshot, tracker *debugTracker) []ResourceCard {
	picker := &lowColorPicker{colors: cfg.Style.ProgressBarColor.Low}
	out := make([]ResourceCard, 0, len(cfg.SystemResources))
	for _, name := range cfg.SystemResources {
		kind := strings.ToUpper(strings.TrimSpace(name))
		var raw *rawCard
		measureName := kind
		if kind == "GPU" {
			measureName = "GPU（缓存）"
		}
		if kind == "NODE" {
			kind = "GO"
		}
		tracker.measure(measureName, func() {
			raw = e.buildResourceCard(kind, snap, cfg)
		})
		if raw == nil {
			continue
		}
		userColor := picker.next()
		per, color := ResourceCircle(raw.pct, userColor)
		out = append(out, ResourceCard{
			Percentage: CircleStyle{Per: per, Color: color},
			Inner:      raw.inner,
			Title:      raw.title,
			Info:       raw.info,
		})
	}
	return out
}

func (e *Engine) collectOtherInfo() OtherInfoView {
	var view OtherInfoView
	var hi *host.InfoStat
	if h, err := host.Info(); err == nil {
		hi = h
	}
	platform := runtime.GOOS
	distro := ""
	hostname := ""
	uptime := 0.0
	bootTime := int64(0)
	if hi != nil {
		if hi.Platform != "" {
			platform = hi.Platform
		}
		distro = hi.OS
		if distro == "" {
			distro = hi.PlatformVersion
		}
		hostname = hi.Hostname
		uptime = float64(hi.Uptime)
		bootTime = int64(hi.BootTime)
	}
	if hostname == "" {
		if hn, err := os.Hostname(); err == nil {
			hostname = hn
		}
	}
	if uptime <= 0 {
		if up, err := host.Uptime(); err == nil {
			uptime = float64(up)
		}
	}
	if bootTime <= 0 && uptime > 0 {
		bootTime = time.Now().Unix() - int64(uptime)
	}
	bootStr := ""
	if bootTime > 0 {
		bootStr = time.Unix(bootTime, 0).Format("01/02 15:04:05")
	}

	pluginCount, adapterCount := 0, 0
	if rt := e.runtimeInfo(); rt != nil {
		pluginCount = rt.PluginTotal()
		adapterCount = rt.AdapterTotal()
	}
	view.OSInfo = InfoLine{Main: platform, Secondary: distro}
	view.Hostname = InfoLine{Main: hostname}
	view.SysTime = InfoLine{Main: FormatUptimeSeconds(uptime, true), Secondary: bootStr}
	view.PluginNum = InfoLine{
		Main:      fmt.Sprintf("%d plugins", pluginCount),
		Secondary: fmt.Sprintf("%d adapters", adapterCount),
	}
	return view
}

func (e *Engine) copyrightHTML() template.HTML {
	wzaiVersion := ""
	if rt := e.runtimeInfo(); rt != nil {
		wzaiVersion = strings.TrimSpace(rt.Version)
	}
	wzaiLabel := `<span class="version">wzai</span>`
	if wzaiVersion != "" {
		wzaiLabel = `<span class="version">wzai ` + htmlEscape(wzaiVersion) + `</span>`
	}
	html := fmt.Sprintf(
		`Created By %s &amp; Yenai-Plugin<span class="version">v%s</span><br>Ported from Yenai-Plugin v%s for wzai &amp; Go <span class="version">%s</span>`,
		wzaiLabel, UpstreamVersion, UpstreamVersion, htmlEscape(runtime.Version()),
	)
	return template.HTML(html)
}

func isHiddenMount(mount, fstype string) bool {
	if strings.HasPrefix(mount, "/System/Volumes/") {
		return true
	}
	for _, seg := range strings.Split(mount, "/") {
		if strings.HasPrefix(seg, ".") {
			return true
		}
	}
	if strings.HasPrefix(fstype, "com.apple.TimeMachine.") {
		return true
	}
	return false
}

func (e *Engine) collectDisks(cfg StateConfig, snap MonitorSnapshot, tracker *debugTracker) DisksView {
	var view DisksView
	partitions, err := disk.Partitions(false)
	if err == nil {
		picker := &lowColorPicker{colors: cfg.Style.ProgressBarColor.Low}
		seen := map[string]bool{}
		for _, p := range partitions {
			mount := p.Mountpoint
			if mount == "" {
				continue
			}
			if runtime.GOOS == "windows" && !windowsPath.MatchString(mount) {
				continue
			}
			if isHiddenMount(mount, p.Fstype) {
				continue
			}
			usage, uerr := disk.Usage(mount)
			if uerr != nil || usage == nil || usage.Total == 0 {
				continue
			}
			if math.IsNaN(usage.UsedPercent) || math.IsInf(usage.UsedPercent, 0) {
				continue
			}
			key := fmt.Sprintf("%d|%d|%.4f|%d", usage.Used, usage.Total, usage.UsedPercent, usage.Free)
			if seen[key] {
				continue
			}
			seen[key] = true
			use := int(math.Round(usage.UsedPercent))
			if use < 0 {
				use = 0
			}
			if use > 100 {
				use = 100
			}
			displayMount := mount
			if mount == "/" {
				displayMount = "/ (根目录)"
			}
			userColor := picker.next()
			color := DiskColor(float64(use), userColor)
			view.DisksSize = append(view.DisksSize, DiskItem{
				Mount:     displayMount,
				Used:      FormatFileSize(float64(usage.Used)),
				Size:      FormatFileSize(float64(usage.Total)),
				Available: FormatFileSize(float64(usage.Free)),
				Type:      p.Fstype,
				Use:       use,
				Color:     color,
				Per:       DiskCircle(float64(use)),
				BarStyle:  template.CSS(fmt.Sprintf("width: %d%%;background: %s;", use, color)),
				DotStyle:  template.CSS(fmt.Sprintf("background: %s;", color)),
			})
		}
	}
	if d := snap.Disk; d != nil && d.Valid {
		if !(cfg.HideIdleDiskIO && d.ReadSec == 0 && d.WriteSec == 0) {
			view.DisksIo = &DiskIOView{
				Read:  FileSizeString(d.ReadSec, false, true),
				Write: FileSizeString(d.WriteSec, false, true),
				Total: FileSizeString(d.ReadSec+d.WriteSec, false, true),
			}
		}
	}
	return view
}
