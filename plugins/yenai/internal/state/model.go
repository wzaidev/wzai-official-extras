package state

import "html/template"

// IconValue is one icon + formatted value pair rendered in bot stats.
type IconValue struct {
	Icon  string
	Value template.HTML
}

// BotCard is one bot status card.
type BotCard struct {
	AvatarPath    template.URL
	Nickname      string
	Status        int
	BotVersion    string
	Platform      string
	BotRunTime    string
	CountContacts []IconValue
	MessageCount  []IconValue
}

// InfoLine is a main/secondary text pair used by the system info box.
type InfoLine struct {
	Main      string
	Secondary string
}

// OtherInfoView matches otherInfo in the template.
type OtherInfoView struct {
	OSInfo    InfoLine
	Hostname  InfoLine
	SysTime   InfoLine
	PluginNum InfoLine
}

// ResourceInfo is one row in a hardware resource card.
type ResourceInfo struct {
	Title string
	Value string
	Used  string
	Total string
	Icon  string
}

// CircleStyle is the SVG ring state for a resource card.
type CircleStyle struct {
	Per   float64
	Color string
}

// ResourceCard is one hardware card (CPU/RAM/SWAP/GPU/Go).
type ResourceCard struct {
	Percentage CircleStyle
	Inner      string
	Title      string
	Info       []ResourceInfo
}

// DiskItem is one filesystem row.
type DiskItem struct {
	Mount     string
	Used      string
	Size      string
	Available string
	Type      string
	Use       int
	Color     string
	Per       float64
	BarStyle  template.CSS
	DotStyle  template.CSS
}

// DiskIOView is the Disk IO speed summary.
type DiskIOView struct {
	Read  string
	Write string
	Total string
}

// DisksView groups filesystem rows and the optional disk IO block.
type DisksView struct {
	DisksSize []DiskItem
	DisksIo   *DiskIOView
}

// SpeedView is upload/download speed with separated size/suffix fields.
type SpeedView struct {
	Upload   SizePart
	Download SizePart
}

// TrafficView is cumulative upload/download traffic.
type TrafficView struct {
	Upload   SizePart
	Download SizePart
}

// NetworkSpeedView matches network.speed in the template.
type NetworkSpeedView struct {
	Iface   string
	Speed   SpeedView
	Traffic *TrafficView
}

// PSItem is one website latency test row (Status/Delay contain colour spans).
type PSItem struct {
	Name   string
	Status template.HTML
	Delay  template.HTML
}

// NetworkView matches network in the template.
type NetworkView struct {
	Speed  *NetworkSpeedView
	PSTest []PSItem
}

// RedisKeyRow is one Keyspace table row.
type RedisKeyRow struct {
	DB      string
	Keys    string
	Expires string
	AvgTTL  string
}

// RedisView matches the redis template section.
type RedisView struct {
	RedisVersion        string
	Uptime              string
	MemoryUsage         string
	UsedMemoryHuman     string
	UsedMemoryPeakHuman string
	ConnectedClients    string
	BlockedClients      string
	TotalCommands       string
	Maxmemory           string
	Keyspace            []RedisKeyRow
}

// ProcRow is one process table row, or a horizontal separator when IsHR.
type ProcRow struct {
	IsHR  bool
	Name  string
	PID   string
	CPU   string
	Mem   string
	State string
}

// ProcessView matches processLoad in the template.
type ProcessView struct {
	All      int
	Running  int
	Blocked  int
	Sleeping int
	Unknown  int
	Order    string
	List     []ProcRow
}

// FastFetchIcon is the coloured glyph of a FastFetch row.
type FastFetchIcon struct {
	Color string
	Icon  string
}

// FastFetchItem is one FastFetch-style system info row.
type FastFetchItem struct {
	Icon  *FastFetchIcon
	Key   string
	Value string
}

// DebugModuleTiming is one module collection duration.
type DebugModuleTiming struct {
	Name string
	MS   float64
}

// DebugReport is the payload of the "#状态debug" extra reply.
type DebugReport struct {
	TotalMS   float64
	Modules   []DebugModuleTiming
	CPUUserMS float64
	CPUSysMS  float64
	RSSBytes  int64
	RSSDelta  int64
}

// PanelData is the complete data set rendered by the status template.
type PanelData struct {
	BotStatusList []BotCard
	OtherInfo     OtherInfoView
	VisualData    []ResourceCard
	Disks         DisksView
	Network       NetworkView
	Redis         *RedisView
	ProcessLoad   *ProcessView
	FastFetch     []FastFetchItem
	Style         StyleConfig
	ConfigMap     map[string]any
	ChartData     ChartData
	HasChart      bool
	IsPro         bool
	IsDebug       bool
	Copyright     template.HTML
	Time          string
	Background    Background
	Debug         *DebugReport
}

// statusPage is what the status html/template executes against.
type statusPage struct {
	*PanelData
	ChartDataJS template.JS
	ConfigJS    template.JS
	CommonCSS   template.CSS
	IndexCSS    template.CSS
	EChartsJS   template.JS
	StyleJS     template.JS
	ChartJS     template.JS
	BackdropCSS template.CSS
}

// monitorPage is what the monitor html/template executes against.
type monitorPage struct {
	HasCPU      bool
	HasRAM      bool
	HasNetwork  bool
	HasDiskIO   bool
	Series      ChartData
	ChartDataJS template.JS
	CommonCSS   template.CSS
	IndexCSS    template.CSS
	EChartsJS   template.JS
	BackdropCSS template.CSS
	Copyright   template.HTML
}

// LaidOutMonitorData is the monitor page payload (returned by BuildMonitor).
type LaidOutMonitorData struct {
	HTML       string
	Background Background
	Series     ChartData
}
