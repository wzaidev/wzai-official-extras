package state

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html/template"
	"strings"
)

func (e *Engine) backdropCSS(previewURI string) template.CSS {
	if previewURI == "" {
		previewURI = tinyGIF
	}
	return template.CSS(fmt.Sprintf(".container{background-image:url(\"%s\")}", previewURI))
}

// RenderStatusHTML renders the complete status panel document with every
// asset (CSS, fonts, icons, ECharts, JS, background) inlined as data URIs /
// script bodies so host.screenshot can render it from a data URL with no
// external dependencies.
func (e *Engine) RenderStatusHTML(data *PanelData) (string, error) {
	if data == nil {
		return "", fmt.Errorf("state: nil panel data")
	}
	a := e.assets
	a.initCSSJS()
	statusTmpl, _, err := a.templates()
	if err != nil {
		return "", err
	}
	chartDataJS := template.JS("null")
	if data.HasChart {
		raw, merr := json.Marshal(data.ChartData)
		if merr != nil {
			return "", fmt.Errorf("state: encode chartData: %w", merr)
		}
		chartDataJS = template.JS(raw)
	}
	cfgObj := data.ConfigMap
	if cfgObj == nil {
		cfgObj = styleJSConfig(data.Style, nil)
	}
	cfgRaw, err := json.Marshal(cfgObj)
	if err != nil {
		return "", fmt.Errorf("state: encode config: %w", err)
	}
	page := &statusPage{
		PanelData:   data,
		ChartDataJS: chartDataJS,
		ConfigJS:    template.JS(cfgRaw),
		CommonCSS:   a.commonCSS,
		IndexCSS:    a.indexCSS,
		EChartsJS:   a.echartsJS,
		StyleJS:     a.styleJS,
		ChartJS:     a.chartJS,
		BackdropCSS: e.backdropCSS(data.Background.PreviewURI),
	}
	var buf bytes.Buffer
	// Grow to reduce reallocations for the ~7 MB document.
	buf.Grow(1 << 20)
	if err := statusTmpl.ExecuteTemplate(&buf, "status", page); err != nil {
		return "", fmt.Errorf("state: render status: %w", err)
	}
	return finalizeHTML(buf.String()), nil
}

// finalizeHTML undoes html/template's UTF-7 hardening escape of "+"
// (&#43;). Data URIs and base64 payloads contain many plus signs and HTML
// entities are valid but bloat the document; "+" is inert in text and quoted
// attributes of our templates, so restoring it is safe and keeps the payload
// under the host's 8 MiB envelope limit.
func finalizeHTML(s string) string {
	if strings.Contains(s, "&#43;") {
		s = strings.ReplaceAll(s, "&#43;", "+")
	}
	return s
}

// RenderMonitorHTML renders the #椰奶监控 page and returns the HTML, the
// background used and the chart series.
func (e *Engine) RenderMonitorHTML() (html string, bg Background, chart ChartData, err error) {
	cfg := e.Config()
	bg = e.resolveBackground(cfg.Style)
	chart = e.mon.ChartSnapshot()
	a := e.assets
	a.initCSSJS()
	_, monitorTmpl, terr := a.templates()
	if terr != nil {
		err = terr
		return
	}
	raw, merr := json.Marshal(chart)
	if merr != nil {
		err = fmt.Errorf("state: encode monitor chartData: %w", merr)
		return
	}
	page := &monitorPage{
		HasCPU:      len(chart.CPU) > 0,
		HasRAM:      len(chart.RAM) > 0,
		HasNetwork:  len(chart.Network.Upload) > 0 || len(chart.Network.Download) > 0,
		HasDiskIO:   len(chart.DisksIO.ReadSpeed) > 0 || len(chart.DisksIO.WriteSpeed) > 0,
		Series:      chart,
		ChartDataJS: template.JS(raw),
		CommonCSS:   a.commonCSS,
		IndexCSS:    a.indexCSS,
		EChartsJS:   a.echartsJS,
		BackdropCSS: template.CSS(string(e.backdropCSS(bg.PreviewURI)) + ".head-box{margin-top:0;}"),
		Copyright:   e.copyrightHTML(),
	}
	var buf bytes.Buffer
	buf.Grow(1 << 20)
	if rerr := monitorTmpl.ExecuteTemplate(&buf, "monitor", page); rerr != nil {
		err = fmt.Errorf("state: render monitor: %w", rerr)
		return
	}
	return finalizeHTML(buf.String()), bg, chart, nil
}

// MonitorFallbackText is the plain text reply when host.screenshot fails for
// the monitor page.
func MonitorFallbackText(chart ChartData) string {
	if len(chart.CPU) == 0 && len(chart.RAM) == 0 && len(chart.Network.Upload) == 0 && len(chart.DisksIO.ReadSpeed) == 0 {
		return "椰奶监控暂无采样数据（请确认 monitor.open 已开启并稍后再试）"
	}
	return fmt.Sprintf(
		"椰奶监控截图失败，当前采样点：CPU %d / RAM %d / 网络 %d / 磁盘IO %d（可检查 wzai 的截图服务配置）",
		len(chart.CPU), len(chart.RAM), len(chart.Network.Upload), len(chart.DisksIO.ReadSpeed),
	)
}

// StatusFallbackText builds the plain text summary used when host.screenshot
// fails or times out.
func StatusFallbackText(data *PanelData) string {
	if data == nil {
		return "椰奶状态截图失败，且没有采集到数据"
	}
	var b bytes.Buffer
	fmt.Fprintln(&b, "椰奶状态（截图失败，以下为文本摘要）")
	for _, bot := range data.BotStatusList {
		fmt.Fprintf(&b, "Bot: %s | 协议: %s | 平台: %s | 运行: %s\n", bot.Nickname, bot.BotVersion, bot.Platform, bot.BotRunTime)
	}
	oi := data.OtherInfo
	fmt.Fprintf(&b, "系统: %s %s | 主机: %s | 运行: %s | 插件: %s\n",
		oi.OSInfo.Main, oi.OSInfo.Secondary, oi.Hostname.Main, oi.SysTime.Main, oi.PluginNum.Main)
	resParts := make([]string, 0, len(data.VisualData))
	for _, card := range data.VisualData {
		detail := ""
		for _, info := range card.Info {
			if info.Used != "" && info.Total != "" {
				detail = info.Used + "/" + info.Total
				break
			}
			if info.Value != "" && detail == "" {
				detail = info.Value
			}
		}
		if detail != "" {
			resParts = append(resParts, fmt.Sprintf("%s %s (%s)", card.Title, card.Inner, detail))
		} else {
			resParts = append(resParts, fmt.Sprintf("%s %s", card.Title, card.Inner))
		}
	}
	if len(resParts) > 0 {
		fmt.Fprintf(&b, "硬件: %s\n", joinWith(resParts, " | "))
	}
	if len(data.Disks.DisksSize) > 0 {
		diskParts := make([]string, 0, len(data.Disks.DisksSize))
		for _, d := range data.Disks.DisksSize {
			diskParts = append(diskParts, fmt.Sprintf("%s %s/%s (%d%%)", d.Mount, d.Used, d.Size, d.Use))
		}
		fmt.Fprintf(&b, "磁盘: %s\n", joinWith(diskParts, " | "))
	}
	if sp := data.Network.Speed; sp != nil {
		fmt.Fprintf(&b, "网络(%s): ↑ %s%s/s ↓ %s%s/s", sp.Iface, sp.Speed.Upload.Size, sp.Speed.Upload.Suffix, sp.Speed.Download.Size, sp.Speed.Download.Suffix)
		if tr := sp.Traffic; tr != nil {
			fmt.Fprintf(&b, " | 流量 ↑ %s%s ↓ %s%s", tr.Upload.Size, tr.Upload.Suffix, tr.Download.Size, tr.Download.Suffix)
		}
		fmt.Fprintln(&b)
	}
	if data.ProcessLoad != nil {
		fmt.Fprintf(&b, "进程: 全部 %d / 运行中 %d / 阻塞 %d / 休眠 %d / 未知 %d\n",
			data.ProcessLoad.All, data.ProcessLoad.Running, data.ProcessLoad.Blocked, data.ProcessLoad.Sleeping, data.ProcessLoad.Unknown)
		top := make([]string, 0, 5)
		for _, row := range data.ProcessLoad.List {
			if row.IsHR {
				continue
			}
			top = append(top, fmt.Sprintf("%s %s%% %s", row.Name, trimPercent(row.CPU), row.Mem))
			if len(top) >= 5 {
				break
			}
		}
		if len(top) > 0 {
			fmt.Fprintf(&b, "Top进程: %s\n", joinWith(top, " | "))
		}
	}
	if data.Redis != nil {
		fmt.Fprintf(&b, "Redis: v%s 内存 %s 连接 %s\n", data.Redis.RedisVersion, data.Redis.UsedMemoryHuman, data.Redis.ConnectedClients)
	}
	return b.String()
}

func trimPercent(s string) string {
	if len(s) > 0 && s[len(s)-1] == '%' {
		return s[:len(s)-1]
	}
	return s
}

func joinWith(list []string, sep string) string {
	var b bytes.Buffer
	for i, s := range list {
		if i > 0 {
			b.WriteString(sep)
		}
		b.WriteString(s)
	}
	return b.String()
}
