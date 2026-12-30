package state

import (
	"fmt"
	"math"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/shirou/gopsutil/v4/process"
)

type procEntry struct {
	name    string
	command string
	pid     int32
	parent  int32
	cpu     float64
	mem     uint64 // RSS bytes
	state   string
}

// collectProcesses gathers process totals, top N processes by CPU/MEM and the
// configured named process list. It is a best-effort Go port of
// ProcessLoad.js; process CPUPercent is the lifetime average on the first
// sample (gopsutil semantics), which is fast and non-blocking.
func collectProcesses(cfg ProcessLoadConfig, isPro bool) (view *ProcessView) {
	if !ShowEnabled(cfg.Show, isPro) {
		return nil
	}
	defer func() {
		if rec := recover(); rec != nil {
			view = nil
		}
	}()

	procs, err := process.Processes()
	if err != nil {
		return nil
	}

	filter := make(map[string]bool, len(cfg.FilterList))
	for _, f := range cfg.FilterList {
		filter[strings.ToLower(strings.TrimSpace(f))] = true
	}

	// Gather per-process details with a small worker pool (process syscalls
	// can be slow on Windows, so bound the number of concurrent probes).
	entries := make([]procEntry, 0, len(procs))
	var mu sync.Mutex
	jobs := make(chan *process.Process)
	workers := 8
	if len(procs) < workers {
		workers = len(procs)
	}
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for p := range jobs {
				name, nerr := p.Name()
				if nerr != nil || name == "" {
					continue
				}
				if filter[strings.ToLower(strings.TrimSpace(name))] {
					continue
				}
				e := procEntry{name: name, pid: p.Pid}
				// Status first (cheap, used for totals even if other calls fail).
				if st, serr := p.Status(); serr == nil && len(st) > 0 {
					e.state = normalizeProcState(st[0])
				} else {
					e.state = "unknown"
				}
				if cpuPct, cerr := p.CPUPercent(); cerr == nil && !math.IsNaN(cpuPct) && cpuPct >= 0 {
					e.cpu = cpuPct
				}
				if mi, merr := p.MemoryInfo(); merr == nil && mi != nil {
					e.mem = mi.RSS
				}
				if ppid, perr := p.Ppid(); perr == nil {
					e.parent = ppid
				}
				if cmd, cerr := p.Cmdline(); cerr == nil {
					e.command = strings.TrimSpace(cmd)
				}
				mu.Lock()
				entries = append(entries, e)
				mu.Unlock()
			}
		}()
	}
	for _, p := range procs {
		jobs <- p
	}
	close(jobs)
	wg.Wait()

	// Status totals cover every process that exposed a name (including
	// filtered ones, matching systeminformation's all/running/... counts).
	totalStatuses := make(map[int32]string, len(procs))
	// Build totals from the gathered entries plus filtered names that were
	// skipped above.
	for _, e := range entries {
		totalStatuses[e.pid] = e.state
	}
	// Re-check filtered processes cheaply for totals (Name + Status only).
	for _, p := range procs {
		if _, seen := totalStatuses[p.Pid]; seen {
			continue
		}
		if _, err := p.Name(); err != nil {
			continue
		}
		st := "unknown"
		if list, err := p.Status(); err == nil && len(list) > 0 {
			st = normalizeProcState(list[0])
		}
		totalStatuses[p.Pid] = st
	}
	running, blocked, sleeping, unknown := 0, 0, 0, 0
	for _, st := range totalStatuses {
		switch st {
		case "running":
			running++
		case "blocked":
			blocked++
		case "sleeping":
			sleeping++
		default:
			unknown++
		}
	}
	view = &ProcessView{
		All:      len(totalStatuses),
		Running:  running,
		Blocked:  blocked,
		Sleeping: sleeping,
		Unknown:  unknown,
		Order:    cfg.ShowMax.Order,
	}

	// Direct children count per parent pid (for the "(n)" suffix).
	childCount := map[int32]int{}
	for _, e := range entries {
		childCount[e.parent]++
	}

	rows := make([]ProcRow, 0, 12)
	inTop := map[int32]bool{}
	var topEntries []procEntry
	if cfg.ShowMax.Show && cfg.ShowMax.ShowNum > 0 {
		n := cfg.ShowMax.ShowNum
		switch cfg.ShowMax.Order {
		case "cpu":
			topEntries = topByCPU(entries, n)
		case "mem":
			topEntries = topByMem(entries, n)
		case "cpu_mem":
			cpuNum := int(math.Ceil(float64(n) / 2))
			memNum := n - cpuNum
			topEntries = append(topEntries, topByCPU(entries, cpuNum)...)
			// Row separator between the two halves.
			if memNum > 0 {
				rows = appendRows(rows, topEntries, inTop, childCount)
				topEntries = nil
				rows = append(rows, ProcRow{IsHR: true})
				topEntries = topByMem(entries, memNum)
			}
		}
	}
	rows = appendRows(rows, topEntries, inTop, childCount)

	// Configured named processes (merged by name/command, skipping pids that
	// are already present in the top list).
	if len(cfg.List) > 0 {
		type merged struct {
			name      string
			pids      []string
			cpu       float64
			mem       uint64
			state     string
			childNums int
		}
		orderKeys := make([]string, 0)
		groups := map[string]*merged{}
		for _, e := range entries {
			if inTop[e.pid] {
				continue
			}
			matched := false
			for _, want := range cfg.List {
				want = strings.TrimSpace(want)
				if want == "" {
					continue
				}
				if processNameMatches(e.name, want) || processCommandMatches(e.command, want) {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
			key := e.name
			if cfg.ShowCmd {
				key = e.command
				if key == "" {
					key = e.name
				}
			}
			g := groups[key]
			if g == nil {
				g = &merged{name: key, pids: []string{strconv.Itoa(int(e.pid))}, cpu: e.cpu, mem: e.mem, state: e.state}
				groups[key] = g
				orderKeys = append(orderKeys, key)
			} else {
				g.pids = append(g.pids, strconv.Itoa(int(e.pid)))
				g.cpu += e.cpu
				g.mem += e.mem
				g.childNums++
			}
		}
		if len(orderKeys) > 0 {
			if len(rows) > 0 {
				rows = append(rows, ProcRow{IsHR: true})
			}
			for _, key := range orderKeys {
				g := groups[key]
				name := g.name
				if g.childNums > 0 {
					name = fmt.Sprintf("%s(%d)", name, g.childNums)
				}
				rows = append(rows, ProcRow{
					Name:  name,
					PID:   strings.Join(g.pids, ","),
					CPU:   fmt.Sprintf("%.1f%%", g.cpu),
					Mem:   FormatFileSize(float64(g.mem)),
					State: g.state,
				})
			}
		}
	}
	view.List = rows
	return view
}

func appendRows(rows []ProcRow, entries []procEntry, inTop map[int32]bool, childCount map[int32]int) []ProcRow {
	for _, e := range entries {
		if inTop[e.pid] {
			continue
		}
		inTop[e.pid] = true
		name := e.name
		if n := childCount[e.pid]; n > 0 {
			name = fmt.Sprintf("%s(%d)", name, n)
		}
		rows = append(rows, ProcRow{
			Name:  name,
			PID:   strconv.Itoa(int(e.pid)),
			CPU:   fmt.Sprintf("%.1f%%", e.cpu),
			Mem:   FormatFileSize(float64(e.mem)),
			State: e.state,
		})
	}
	return rows
}

func topByCPU(entries []procEntry, n int) []procEntry {
	if n <= 0 {
		return nil
	}
	cp := make([]procEntry, len(entries))
	copy(cp, entries)
	sort.SliceStable(cp, func(i, j int) bool {
		if cp[i].cpu != cp[j].cpu {
			return cp[i].cpu > cp[j].cpu
		}
		if cp[i].mem != cp[j].mem {
			return cp[i].mem > cp[j].mem
		}
		return cp[i].pid < cp[j].pid
	})
	if len(cp) > n {
		cp = cp[:n]
	}
	return cp
}

func topByMem(entries []procEntry, n int) []procEntry {
	if n <= 0 {
		return nil
	}
	cp := make([]procEntry, len(entries))
	copy(cp, entries)
	sort.SliceStable(cp, func(i, j int) bool {
		if cp[i].mem != cp[j].mem {
			return cp[i].mem > cp[j].mem
		}
		if cp[i].cpu != cp[j].cpu {
			return cp[i].cpu > cp[j].cpu
		}
		return cp[i].pid < cp[j].pid
	})
	if len(cp) > n {
		cp = cp[:n]
	}
	return cp
}

// normalizeProcState folds gopsutil status strings into the four categories
// shown by the panel.
func normalizeProcState(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "running", "run":
		return "running"
	case "blocked", "waiting", "wakekill", "waking", "disk-sleep", "lock":
		return "blocked"
	case "sleeping", "sleep", "idle", "stopped", "tracing-stop", "parked":
		return "sleeping"
	default:
		return "unknown"
	}
}

func processNameMatches(name, want string) bool {
	name = strings.TrimSpace(name)
	want = strings.TrimSpace(want)
	if name == "" || want == "" {
		return false
	}
	if strings.EqualFold(name, want) {
		return true
	}
	base := name
	if runtime.GOOS == "windows" {
		base = strings.TrimSuffix(name, ".exe")
		base = strings.TrimSuffix(base, ".EXE")
		if strings.EqualFold(base, want) || strings.EqualFold(name, want+".exe") {
			return true
		}
	}
	return false
}

func processCommandMatches(cmd, want string) bool {
	cmd = strings.TrimSpace(cmd)
	want = strings.TrimSpace(want)
	if cmd == "" || want == "" {
		return false
	}
	return strings.EqualFold(cmd, want)
}
