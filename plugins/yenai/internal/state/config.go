package state

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ykit"
)

// SiteConfig is one website latency test target.
type SiteConfig struct {
	Name     string
	URL      string
	UseProxy bool
}

// PSTestConfig mirrors state.yaml psTestSites.
type PSTestConfig struct {
	Show      string // "true" | "false" | "pro"
	List      []SiteConfig
	Timeout   int // milliseconds
	ConcurNum int
}

// MonitorConfig mirrors state.yaml monitor.
type MonitorConfig struct {
	Open              bool
	Interval          time.Duration
	SaveNumber        int
	NetworkInterface  string
	OpenRedisSaveData bool
}

// ShowMaxConfig mirrors processLoad.showMax.
type ShowMaxConfig struct {
	Show    bool
	ShowNum int
	Order   string // cpu | mem | cpu_mem
}

// ProcessLoadConfig mirrors state.yaml processLoad.
type ProcessLoadConfig struct {
	Show       string // "true" | "false" | "pro"
	ShowCmd    bool
	ShowMax    ShowMaxConfig
	List       []string
	FilterList []string
}

// ChartsConfig mirrors state.yaml chartsCfg.
type ChartsConfig struct {
	Show  string // "true" | "false" | "pro"
	Color []string
}

// ProgressBarColorConfig mirrors style.progressBarColor.
type ProgressBarColorConfig struct {
	High   string
	Medium string
	Low    []string
}

// StyleConfig mirrors state.yaml style.
type StyleConfig struct {
	Backdrop          string
	BackdropDefault   string
	ProgressBarColor  ProgressBarColorConfig
	RedisInfoValColor string
	StartColumn       bool
}

// StateConfig is the parsed plugin configuration for the status panel.
type StateConfig struct {
	DefaultState     bool
	NoPro            bool
	AvatarDownloader bool

	PSTestSites     PSTestConfig
	Monitor         MonitorConfig
	SystemResources []string
	ProcessLoad     ProcessLoadConfig
	ChartsCfg       ChartsConfig
	Style           StyleConfig

	ShowFastFetch  string // "true" | "false" | "pro" | "default"
	ShowRedisInfo  string // "true" | "false" | "pro"
	RedisAddr      string
	HideIdleDiskIO bool
	ClosedChart    bool
}

// DefaultStateConfig returns the built-in defaults. The panel enables all
// sections by default (status command usable, process list top 6, fastfetch
// on, website test on; Redis off until redis_addr is configured).
func DefaultStateConfig() StateConfig {
	return StateConfig{
		DefaultState:     true,
		NoPro:            false,
		AvatarDownloader: false,
		PSTestSites: PSTestConfig{
			Show: "true",
			List: []SiteConfig{
				{Name: "Baidu", URL: "https://baidu.com"},
				{Name: "Google", URL: "https://google.com", UseProxy: true},
			},
			Timeout:   5000,
			ConcurNum: 5,
		},
		Monitor: MonitorConfig{
			Open:              true,
			Interval:          60 * time.Second,
			SaveNumber:        60,
			NetworkInterface:  "",
			OpenRedisSaveData: false,
		},
		SystemResources: []string{"CPU", "RAM", "SWAP", "GPU"},
		ProcessLoad: ProcessLoadConfig{
			Show:    "true",
			ShowCmd: false,
			ShowMax: ShowMaxConfig{Show: true, ShowNum: 6, Order: "mem"},
			List:    defaultProcessList(),
			FilterList: []string{
				"System Idle Process",
			},
		},
		ChartsCfg: ChartsConfig{
			Show:  "true",
			Color: []string{"#2ec7c9", "#b6a2de"},
		},
		Style: StyleConfig{
			Backdrop:        "",
			BackdropDefault: "random",
			ProgressBarColor: ProgressBarColorConfig{
				High:   "#d73403",
				Medium: "#ffa500",
				Low:    []string{"#84A0DF", "#2EC272", "#8070F9"},
			},
			RedisInfoValColor: "#485ab6",
			StartColumn:       true,
		},
		ShowFastFetch:  "true",
		ShowRedisInfo:  "false",
		RedisAddr:      "",
		HideIdleDiskIO: true,
		ClosedChart:    false,
	}
}

func defaultProcessList() []string {
	list := []string{"node", "redis-server", "chromium"}
	shell := ""
	if s := os.Getenv("SHELL"); s != "" {
		shell = filepath.Base(s)
	} else if s := os.Getenv("COMSPEC"); s != "" {
		shell = filepath.Base(s)
	}
	if shell == "" {
		if runtime.GOOS == "windows" {
			shell = "cmd.exe"
		} else {
			shell = "sh"
		}
	}
	list = append(list, shell)
	if self := selfProcessName(); self != "" {
		list = append(list, self)
	}
	return dedupeStrings(list)
}

func selfProcessName() string {
	if len(os.Args) == 0 || os.Args[0] == "" {
		return ""
	}
	return filepath.Base(os.Args[0])
}

func dedupeStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// showValue normalizes a config value that may be bool, string or number to
// "true", "false", "pro" or another lowercase token.
func showValue(c *ykit.Config, def string, path ...string) string {
	raw, ok := c.Get(path...)
	if !ok || raw == nil {
		return def
	}
	var s string
	switch v := raw.(type) {
	case bool:
		if v {
			s = "true"
		} else {
			s = "false"
		}
	case string:
		s = strings.ToLower(strings.TrimSpace(v))
	case float64:
		if v != 0 {
			s = "true"
		} else {
			s = "false"
		}
	default:
		s = strings.ToLower(strings.TrimSpace(c.String(path...)))
	}
	if s == "" {
		return def
	}
	return s
}

// ParseStateConfig parses the plugin config map (full external.yenai.config)
// into a StateConfig, accepting camelCase and snake_case keys alike.
func ParseStateConfig(cfg *ykit.Config) StateConfig {
	out := DefaultStateConfig()
	if cfg == nil {
		return out
	}
	root := cfg
	// Accept the state section either at top level or wrapped under a "state"
	// object (e.g. {state: {...}}). A top-level state key wins when present.
	topKeys := []string{"default_state", "style", "monitor", "ps_test_sites", "system_resources", "process_load", "show_fast_fetch"}
	hasTop := false
	for _, k := range topKeys {
		if cfg.Has(k) {
			hasTop = true
			break
		}
	}
	if !hasTop {
		if sub := cfg.MapAt("state"); sub != nil {
			root = ykit.NewConfig(sub)
		}
	}

	out.DefaultState = root.BoolOr(out.DefaultState, "default_state")
	out.NoPro = root.BoolOr(out.NoPro, "no_pro")
	out.AvatarDownloader = root.BoolOr(out.AvatarDownloader, "avatar_downloader")

	// psTestSites
	ps := root.Sub("ps_test_sites")
	out.PSTestSites.Show = showValue(ps, out.PSTestSites.Show, "show")
	if t := ps.IntOr(out.PSTestSites.Timeout, "timeout"); t > 0 {
		out.PSTestSites.Timeout = t
	}
	if n := ps.IntOr(out.PSTestSites.ConcurNum, "concur_num"); n > 0 {
		out.PSTestSites.ConcurNum = n
	}
	if root.Has("ps_test_sites", "list") {
		sites := make([]SiteConfig, 0)
		if list, ok := ps.Get("list"); ok {
			if arr, ok := list.([]any); ok {
				for _, item := range arr {
					m, ok := item.(map[string]any)
					if !ok {
						continue
					}
					sc := ykit.NewConfig(m)
					url := strings.TrimSpace(sc.String("url"))
					if url == "" {
						continue
					}
					name := strings.TrimSpace(sc.String("name"))
					if name == "" {
						name = url
					}
					sites = append(sites, SiteConfig{Name: name, URL: url, UseProxy: sc.Bool("use_proxy")})
				}
			}
		}
		out.PSTestSites.List = sites
	}

	// monitor
	mon := root.Sub("monitor")
	out.Monitor.Open = mon.BoolOr(out.Monitor.Open, "open")
	if ms := mon.IntOr(int(out.Monitor.Interval/time.Millisecond), "get_data_interval"); ms > 0 {
		if ms < 500 {
			ms = 500
		}
		out.Monitor.Interval = time.Duration(ms) * time.Millisecond
	}
	if n := mon.IntOr(out.Monitor.SaveNumber, "save_data_number"); n > 0 {
		out.Monitor.SaveNumber = n
	}
	out.Monitor.NetworkInterface = strings.TrimSpace(mon.String("network_interface"))
	out.Monitor.OpenRedisSaveData = mon.BoolOr(out.Monitor.OpenRedisSaveData, "open_redis_save_data")

	// systemResources
	if root.Has("system_resources") {
		rawList := root.StringList("system_resources")
		res := make([]string, 0, len(rawList))
		for _, name := range rawList {
			u := strings.ToUpper(strings.TrimSpace(name))
			switch u {
			case "CPU", "RAM", "SWAP", "GPU", "GO", "NODE":
				res = append(res, u)
			}
		}
		out.SystemResources = res
	}

	// processLoad
	pl := root.Sub("process_load")
	out.ProcessLoad.Show = showValue(pl, out.ProcessLoad.Show, "show")
	out.ProcessLoad.ShowCmd = pl.BoolOr(out.ProcessLoad.ShowCmd, "show_cmd")
	sm := pl.Sub("show_max")
	out.ProcessLoad.ShowMax.Show = sm.BoolOr(out.ProcessLoad.ShowMax.Show, "show")
	if n := sm.IntOr(out.ProcessLoad.ShowMax.ShowNum, "show_num"); n >= 0 {
		out.ProcessLoad.ShowMax.ShowNum = n
	}
	switch order := strings.ToLower(strings.TrimSpace(sm.StringOr(out.ProcessLoad.ShowMax.Order, "order"))); order {
	case "cpu", "mem", "cpu_mem":
		out.ProcessLoad.ShowMax.Order = order
	}
	if root.Has("process_load", "list") {
		out.ProcessLoad.List = dedupeStrings(pl.StringList("list"))
	}
	if root.Has("process_load", "filter_list") {
		out.ProcessLoad.FilterList = pl.StringList("filter_list")
	}

	// chartsCfg
	cc := root.Sub("charts_cfg")
	out.ChartsCfg.Show = showValue(cc, out.ChartsCfg.Show, "show")
	if root.Has("charts_cfg", "color") {
		if colors := cc.StringList("color"); len(colors) > 0 {
			out.ChartsCfg.Color = colors
		}
	}

	// style
	st := root.Sub("style")
	if raw, ok := st.Get("backdrop"); ok {
		switch v := raw.(type) {
		case bool:
			if v {
				out.Style.Backdrop = ""
			} else {
				out.Style.Backdrop = "false"
			}
		default:
			out.Style.Backdrop = strings.TrimSpace(st.String("backdrop"))
		}
	}
	out.Style.BackdropDefault = strings.TrimSpace(st.StringOr(out.Style.BackdropDefault, "backdrop_default"))
	pbc := st.Sub("progress_bar_color")
	out.Style.ProgressBarColor.High = pbc.StringOr(out.Style.ProgressBarColor.High, "high")
	out.Style.ProgressBarColor.Medium = pbc.StringOr(out.Style.ProgressBarColor.Medium, "medium")
	if raw, ok := pbc.Get("low"); ok {
		switch v := raw.(type) {
		case string:
			if v = strings.TrimSpace(v); v != "" {
				out.Style.ProgressBarColor.Low = []string{v}
			}
		default:
			if lows := pbc.StringList("low"); len(lows) > 0 {
				out.Style.ProgressBarColor.Low = lows
			}
		}
	}
	out.Style.RedisInfoValColor = st.StringOr(out.Style.RedisInfoValColor, "redis_info_val_color")
	out.Style.StartColumn = st.BoolOr(out.Style.StartColumn, "start_column")

	// other / legacy flat aliases
	if out.Style.Backdrop == "" {
		// support legacy flat keys style.backdrop already handled; also accept
		// top-level "backdrop" / "backdrop_default" for convenience.
		if root.Has("backdrop") {
			out.Style.Backdrop = strings.TrimSpace(root.String("backdrop"))
		}
		if root.Has("backdrop_default") {
			out.Style.BackdropDefault = strings.TrimSpace(root.StringOr(out.Style.BackdropDefault, "backdrop_default"))
		}
	}

	out.ShowFastFetch = showValue(root, out.ShowFastFetch, "show_fast_fetch")
	out.ShowRedisInfo = showValue(root, out.ShowRedisInfo, "show_redis_info")
	out.RedisAddr = strings.TrimSpace(root.String("redis_addr"))
	if out.RedisAddr == "" {
		out.RedisAddr = strings.TrimSpace(root.String("redis", "addr"))
	}
	out.HideIdleDiskIO = root.BoolOr(out.HideIdleDiskIO, "hide_idle_disk_io")
	out.ClosedChart = root.BoolOr(out.ClosedChart, "closed_chart")
	return out
}

// ShowEnabled evaluates a "true" | "false" | "pro" visibility setting.
func ShowEnabled(show string, isPro bool) bool {
	switch strings.ToLower(strings.TrimSpace(show)) {
	case "", "true", "1", "yes", "on":
		return true
	case "false", "0", "no", "off":
		return false
	case "pro":
		return isPro
	default:
		return true
	}
}

// ShowFastFetchEnabled evaluates show_fast_fetch including the "default" mode
// (visible everywhere except Windows for non-pro renders).
func (c StateConfig) ShowFastFetchEnabled(isPro bool) bool {
	switch strings.ToLower(strings.TrimSpace(c.ShowFastFetch)) {
	case "false", "0", "off":
		return false
	case "pro":
		return isPro
	case "default":
		if runtime.GOOS == "windows" {
			return isPro
		}
		return true
	default:
		return true
	}
}

// JSConfig returns the camelCase config object consumed by style.js and
// chart.js in the rendered page (var Config = ...).
func (c StateConfig) JSConfig() map[string]any {
	return styleJSConfig(c.Style, c.ChartsCfg.Color)
}

func styleJSConfig(style StyleConfig, chartColors []string) map[string]any {
	if len(chartColors) == 0 {
		chartColors = []string{"#2ec7c9", "#b6a2de"}
	}
	low := style.ProgressBarColor.Low
	if low == nil {
		low = []string{}
	}
	return map[string]any{
		"style": map[string]any{
			"startColumn":       style.StartColumn,
			"redisInfoValColor": style.RedisInfoValColor,
			"progressBarColor": map[string]any{
				"high":   style.ProgressBarColor.High,
				"medium": style.ProgressBarColor.Medium,
				"low":    low,
			},
		},
		"chartsCfg": map[string]any{
			"show":  true,
			"color": chartColors,
		},
	}
}
