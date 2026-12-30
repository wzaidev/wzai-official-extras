package state

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"html/template"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ykit"
)

func newTestEngine(t *testing.T) *Engine {
	t.Helper()
	rt := ykit.NewRuntime(ykit.NewHostClient())
	t.Cleanup(rt.Host.Close)
	return NewEngine(rt, os.DirFS("../../resources"))
}

func TestFileSizeDurationColors(t *testing.T) {
	sizeCases := []struct {
		in   float64
		want string
	}{
		{0, "0.00 B"},
		{512, "512.00 B"},
		{1023, "1023.00 B"},
		{1024, "1.00 KB"},
		{1536, "1.50 KB"},
		{1048576, "1.00 MB"},
		{5 * 1024 * 1024 * 1024, "5.00 GB"},
		{2 * 1024 * 1024 * 1024 * 1024, "2.00 TB"},
	}
	for _, c := range sizeCases {
		if got := FormatFileSize(c.in); got != c.want {
			t.Errorf("FormatFileSize(%v) = %q want %q", c.in, got, c.want)
		}
	}
	if got := FileSizeString(1024, false, true); got != "1.00 KB" {
		t.Errorf("FileSizeString(1024,false,true) = %q", got)
	}
	if got := FileSizeString(512, false, true); got != "0.50 KB" {
		t.Errorf("FileSizeString(512,false,true) = %q", got)
	}
	if got := FileSizeString(0, false, true); got != "0.00 KB" {
		t.Errorf("FileSizeString(0,false,true) = %q", got)
	}
	if got := FileSizeParts(1536, false, true); got != (SizePart{Size: "1.50", Suffix: " KB"}) {
		t.Errorf("parts 1536 = %+v", got)
	}
	if got := FileSizeParts(512, true, true); got != (SizePart{Size: "512.00", Suffix: " B"}) {
		t.Errorf("parts 512 = %+v", got)
	}
	if got := FileSizeParts(2048, false, false); got != (SizePart{Size: "2.00", Suffix: " K"}) {
		t.Errorf("parts 2048 no suffix = %+v", got)
	}
	if got := FileSizeParts(float64(1024*1024), false, true); got.Size != "1.00" || got.Suffix != " MB" {
		t.Errorf("parts 1MB = %+v", got)
	}

	if got := FormatDuration(0, true); got != "0天 00:00:00" {
		t.Errorf("duration 0 = %q", got)
	}
	if got := FormatDuration(90061, true); got != "1天 01:01:01" {
		t.Errorf("duration 90061 = %q", got)
	}
	if got := FormatDuration(90061, false); got != "1天01:01:01" {
		t.Errorf("duration compact = %q", got)
	}
	if got := FormatDuration(3600, true); got != "0天 01:00:00" {
		t.Errorf("duration 3600 = %q", got)
	}
	if got := FormatDuration(-5, true); got != "0天 00:00:00" {
		t.Errorf("negative duration = %q", got)
	}

	for _, c := range []struct{ in, want string }{
		{"1234567", "1,234,567"},
		{"123", "123"},
		{"1000", "1,000"},
		{"-1234", "-1,234"},
		{"123456", "123,456"},
	} {
		if got := FormatCommas(c.in); got != c.want {
			t.Errorf("FormatCommas(%q) = %q want %q", c.in, got, c.want)
		}
	}

	const rp = 3.14 * 88
	per, col := ResourceCircle(0.95, "#abc")
	if col != "var(--high-color)" || math.Abs(per-(rp-rp*0.95)) > 1e-9 {
		t.Errorf("circle high = %v %q", per, col)
	}
	per, col = ResourceCircle(0.85, "#abc")
	if col != "var(--medium-color)" || math.Abs(per-(rp-rp*0.85)) > 1e-9 {
		t.Errorf("circle medium = %v %q", per, col)
	}
	if _, col = ResourceCircle(0.5, "#abc"); col != "#abc" {
		t.Errorf("circle low user color = %q", col)
	}
	if _, col = ResourceCircle(0.5, ""); col != "var(--low-color)" {
		t.Errorf("circle low fallback = %q", col)
	}
	if _, col = ResourceCircle(0.8, "#abc"); col != "var(--medium-color)" {
		t.Errorf("circle 0.8 boundary = %q", col)
	}
	if _, col = ResourceCircle(0.9, "#abc"); col != "var(--high-color)" {
		t.Errorf("circle 0.9 boundary = %q", col)
	}

	const dp = 3.14 * 54
	if got := DiskCircle(50); math.Abs(got-dp*(1-0.5)) > 1e-9 {
		t.Errorf("DiskCircle(50) = %v", got)
	}
	if DiskColor(90, "") != "var(--high-color)" || DiskColor(70, "") != "var(--medium-color)" || DiskColor(69, "") != "var(--low-color)" || DiskColor(69, "#abc") != "#abc" {
		t.Error("DiskColor thresholds wrong")
	}

	if formatGHz(3200) != "3.2GHz" || formatGHz(3600) != "3.6GHz" || formatGHz(1234) != "1.23GHz" || formatGHz(0) != "" {
		t.Errorf("formatGHz wrong: %q %q %q", formatGHz(3200), formatGHz(3600), formatGHz(1234))
	}

	p := &lowColorPicker{colors: []string{"a", "b"}}
	if p.next() != "a" || p.next() != "b" || p.next() != "a" {
		t.Error("low color rotation wrong")
	}
	if (&lowColorPicker{}).next() != "" {
		t.Error("empty picker should yield empty")
	}
}

func TestStateConfigDefaultsAndAliases(t *testing.T) {
	def := DefaultStateConfig()
	if !def.DefaultState || def.NoPro {
		t.Errorf("default flags wrong: %+v", def)
	}
	if strings.Join(def.SystemResources, ",") != "CPU,RAM,SWAP,GPU" {
		t.Errorf("default resources = %v", def.SystemResources)
	}
	if def.PSTestSites.Show != "true" || len(def.PSTestSites.List) != 2 || def.PSTestSites.Timeout != 5000 || def.PSTestSites.ConcurNum != 5 {
		t.Errorf("default psTest = %+v", def.PSTestSites)
	}
	if def.PSTestSites.List[0].Name != "Baidu" || def.PSTestSites.List[1].Name != "Google" {
		t.Errorf("default sites = %+v", def.PSTestSites.List)
	}
	if !def.Monitor.Open || def.Monitor.Interval != 60*time.Second || def.Monitor.SaveNumber != 60 {
		t.Errorf("default monitor = %+v", def.Monitor)
	}
	if def.ProcessLoad.Show != "true" || !def.ProcessLoad.ShowMax.Show || def.ProcessLoad.ShowMax.ShowNum != 6 || def.ProcessLoad.ShowMax.Order != "mem" || len(def.ProcessLoad.FilterList) == 0 {
		t.Errorf("default process = %+v", def.ProcessLoad)
	}
	if def.ChartsCfg.Show != "true" || len(def.ChartsCfg.Color) != 2 {
		t.Errorf("default charts = %+v", def.ChartsCfg)
	}
	if def.Style.BackdropDefault != "random" || len(def.Style.ProgressBarColor.Low) != 3 || def.Style.ProgressBarColor.High != "#d73403" || !def.Style.StartColumn {
		t.Errorf("default style = %+v", def.Style)
	}
	if def.ShowFastFetch != "true" || def.ShowRedisInfo != "false" || !def.HideIdleDiskIO || def.ClosedChart {
		t.Errorf("default toggles wrong: %+v", def)
	}

	empty := ParseStateConfig(ykit.EmptyConfig())
	if empty.DefaultState != def.DefaultState || empty.ShowRedisInfo != "false" || empty.ProcessLoad.ShowMax.ShowNum != 6 {
		t.Errorf("empty config should equal defaults: %+v", empty)
	}

	snakeJSON := `{
		"default_state": false, "no_pro": true, "avatar_downloader": true,
		"ps_test_sites": {"show": "pro", "list": [{"name": "Local", "url": "http://127.0.0.1:1", "use_proxy": true}], "timeout": 1234, "concur_num": 2},
		"monitor": {"open": false, "get_data_interval": 100, "save_data_number": 5, "network_interface": "eth0"},
		"system_resources": ["CPU", "Go", "NODE", "gpu", "bad"],
		"process_load": {"show": "pro", "show_cmd": true, "show_max": {"show": false, "show_num": 3, "order": "cpu_mem"}, "list": ["a", "a", "b"], "filter_list": ["X"]},
		"charts_cfg": {"show": "false", "color": ["#111"]},
		"style": {"backdrop": "http://example.invalid/bg.jpg", "backdrop_default": "2.jpg", "progress_bar_color": {"high": "#1", "medium": "#2", "low": "#3"}, "redis_info_val_color": "#4", "start_column": false},
		"show_fast_fetch": "pro", "show_redis_info": "pro", "redis_addr": "127.0.0.1:6379", "hide_idle_disk_io": false, "closed_chart": true
	}`
	cfg, err := ykit.ParseConfig([]byte(snakeJSON))
	if err != nil {
		t.Fatal(err)
	}
	sc := ParseStateConfig(cfg)
	if sc.DefaultState || !sc.NoPro || !sc.AvatarDownloader {
		t.Errorf("snake flags = %+v", sc)
	}
	if sc.PSTestSites.Show != "pro" || sc.PSTestSites.Timeout != 1234 || sc.PSTestSites.ConcurNum != 2 || len(sc.PSTestSites.List) != 1 || !sc.PSTestSites.List[0].UseProxy {
		t.Errorf("snake psTest = %+v", sc.PSTestSites)
	}
	if sc.Monitor.Open || sc.Monitor.Interval != 500*time.Millisecond || sc.Monitor.SaveNumber != 5 || sc.Monitor.NetworkInterface != "eth0" {
		t.Errorf("snake monitor = %+v", sc.Monitor)
	}
	if strings.Join(sc.SystemResources, ",") != "CPU,GO,NODE,GPU" {
		t.Errorf("snake resources = %v", sc.SystemResources)
	}
	if sc.ProcessLoad.Show != "pro" || !sc.ProcessLoad.ShowCmd || sc.ProcessLoad.ShowMax.Show || sc.ProcessLoad.ShowMax.ShowNum != 3 || sc.ProcessLoad.ShowMax.Order != "cpu_mem" {
		t.Errorf("snake process = %+v", sc.ProcessLoad)
	}
	if strings.Join(sc.ProcessLoad.List, ",") != "a,b" || strings.Join(sc.ProcessLoad.FilterList, ",") != "X" {
		t.Errorf("snake process lists = %v %v", sc.ProcessLoad.List, sc.ProcessLoad.FilterList)
	}
	if sc.ChartsCfg.Show != "false" || strings.Join(sc.ChartsCfg.Color, ",") != "#111" {
		t.Errorf("snake charts = %+v", sc.ChartsCfg)
	}
	if sc.Style.Backdrop != "http://example.invalid/bg.jpg" || sc.Style.BackdropDefault != "2.jpg" || sc.Style.StartColumn || sc.Style.RedisInfoValColor != "#4" {
		t.Errorf("snake style = %+v", sc.Style)
	}
	if strings.Join(sc.Style.ProgressBarColor.Low, ",") != "#3" || sc.Style.ProgressBarColor.High != "#1" || sc.Style.ProgressBarColor.Medium != "#2" {
		t.Errorf("snake progress colors = %+v", sc.Style.ProgressBarColor)
	}
	if sc.ShowFastFetch != "pro" || sc.ShowRedisInfo != "pro" || sc.RedisAddr != "127.0.0.1:6379" || sc.HideIdleDiskIO || !sc.ClosedChart {
		t.Errorf("snake toggles = %+v", sc)
	}

	camelJSON := `{
		"defaultState": false, "noPro": true, "avatarDownloader": true,
		"psTestSites": {"show": "pro", "list": [{"name": "Local", "url": "http://127.0.0.1:1", "useProxy": true}], "timeout": 1234, "concurNum": 2},
		"monitor": {"open": false, "getDataInterval": 100, "saveDataNumber": 5, "networkInterface": "eth0"},
		"systemResources": ["CPU", "Go", "NODE", "gpu", "bad"],
		"processLoad": {"show": "pro", "showCmd": true, "showMax": {"show": false, "showNum": 3, "order": "cpu_mem"}, "list": ["a", "a", "b"], "filterList": ["X"]},
		"chartsCfg": {"show": "false", "color": ["#111"]},
		"style": {"backdrop": "http://example.invalid/bg.jpg", "backdropDefault": "2.jpg", "progressBarColor": {"high": "#1", "medium": "#2", "low": "#3"}, "redisInfoValColor": "#4", "startColumn": false},
		"showFastFetch": "pro", "showRedisInfo": "pro", "redisAddr": "127.0.0.1:6379", "hideIdleDiskIO": false, "closedChart": true
	}`
	cfg2, err := ykit.ParseConfig([]byte(camelJSON))
	if err != nil {
		t.Fatal(err)
	}
	sc2 := ParseStateConfig(cfg2)
	if sc2.DefaultState != sc.DefaultState || sc2.NoPro != sc.NoPro || sc2.Style.Backdrop != sc.Style.Backdrop || sc2.ProcessLoad.ShowMax.Order != sc.ProcessLoad.ShowMax.Order || sc2.ShowFastFetch != sc.ShowFastFetch || sc2.Monitor.Interval != sc.Monitor.Interval || sc2.RedisAddr != sc.RedisAddr {
		t.Errorf("camel parse differs from snake: %+v vs %+v", sc2, sc)
	}

	// Nested "state" wrapper is accepted.
	wrapped, _ := ykit.ParseConfig([]byte(`{"state": {"default_state": false, "style": {"backdrop_default": "1.jpg"}}}`))
	wrappedCfg := ParseStateConfig(wrapped)
	if wrappedCfg.DefaultState || wrappedCfg.Style.BackdropDefault != "1.jpg" {
		t.Errorf("wrapped config = %+v", wrappedCfg)
	}

	// Empty explicit site list hides psTest; explicit empty systemResources list is respected.
	explicit, _ := ykit.ParseConfig([]byte(`{"ps_test_sites": {"list": []}, "system_resources": [], "style": {"backdrop": false}}`))
	explicitCfg := ParseStateConfig(explicit)
	if explicitCfg.PSTestSites.List == nil || len(explicitCfg.PSTestSites.List) != 0 {
		t.Errorf("explicit empty list = %#v", explicitCfg.PSTestSites.List)
	}
	if explicitCfg.SystemResources == nil || len(explicitCfg.SystemResources) != 0 {
		t.Errorf("explicit empty resources = %#v", explicitCfg.SystemResources)
	}
	if explicitCfg.Style.Backdrop != "false" {
		t.Errorf("backdrop false = %q", explicitCfg.Style.Backdrop)
	}

	if !ShowEnabled("true", false) || ShowEnabled("false", true) || ShowEnabled("pro", false) || !ShowEnabled("pro", true) || !ShowEnabled("", false) {
		t.Error("ShowEnabled wrong")
	}
	if !def.ShowFastFetchEnabled(false) || !def.ShowFastFetchEnabled(true) {
		t.Error("ShowFastFetch default 'true' should always show")
	}
	proCfg := def
	proCfg.ShowFastFetch = "pro"
	if proCfg.ShowFastFetchEnabled(false) || !proCfg.ShowFastFetchEnabled(true) {
		t.Error("ShowFastFetch pro wrong")
	}
	defFast := def
	defFast.ShowFastFetch = "default"
	wantFast := runtime.GOOS != "windows"
	if defFast.ShowFastFetchEnabled(false) != wantFast || !defFast.ShowFastFetchEnabled(true) {
		t.Error("ShowFastFetch default mode wrong")
	}

	js := def.JSConfig()
	b, _ := json.Marshal(js)
	if !strings.Contains(string(b), `"progressBarColor"`) || !strings.Contains(string(b), `"chartsCfg"`) || !strings.Contains(string(b), `"startColumn":true`) {
		t.Errorf("JSConfig shape = %s", b)
	}
}

func TestWOFFEncoderAndAssets(t *testing.T) {
	e := newTestEngine(t)
	ttf, err := e.assets.read("common/font/jnt.ttf")
	if err != nil || len(ttf) == 0 {
		t.Fatalf("read jnt.ttf: %v", err)
	}
	woff, err := encodeWOFF(ttf)
	if err != nil {
		t.Fatalf("encodeWOFF: %v", err)
	}
	if len(woff) >= len(ttf) {
		t.Errorf("woff not smaller: %d >= %d", len(woff), len(ttf))
	}
	if string(woff[:4]) != "wOFF" {
		t.Fatalf("signature = %q", woff[:4])
	}
	if length := binary.BigEndian.Uint32(woff[8:12]); int(length) != len(woff) {
		t.Errorf("woff length field %d != %d", length, len(woff))
	}
	flavor := binary.BigEndian.Uint32(woff[4:8])
	if flavor != binary.BigEndian.Uint32(ttf[0:4]) {
		t.Error("flavor mismatch")
	}

	// Parse TTF tables.
	origNum := int(binary.BigEndian.Uint16(ttf[4:6]))
	origTables := map[uint32][]byte{}
	for i := 0; i < origNum; i++ {
		rec := ttf[12+16*i : 12+16*(i+1)]
		tag := binary.BigEndian.Uint32(rec[0:4])
		off := binary.BigEndian.Uint32(rec[8:12])
		ln := binary.BigEndian.Uint32(rec[12:16])
		origTables[tag] = ttf[off : off+ln]
	}
	num := int(binary.BigEndian.Uint16(woff[12:14]))
	if num != origNum {
		t.Fatalf("numTables %d != %d", num, origNum)
	}
	var prevTag uint32
	seen := map[uint32]bool{}
	for i := 0; i < num; i++ {
		rec := woff[44+20*i : 44+20*(i+1)]
		tag := binary.BigEndian.Uint32(rec[0:4])
		if i > 0 && tag <= prevTag {
			t.Errorf("table directory not sorted at %d", i)
		}
		prevTag = tag
		off := binary.BigEndian.Uint32(rec[4:8])
		compLen := binary.BigEndian.Uint32(rec[8:12])
		origLen := binary.BigEndian.Uint32(rec[12:16])
		comp := woff[off : off+compLen]
		var data []byte
		if compLen < origLen {
			zr, zerr := zlib.NewReader(bytes.NewReader(comp))
			if zerr != nil {
				t.Fatalf("zlib reader for %08x: %v", tag, zerr)
			}
			data, zerr = io.ReadAll(zr)
			_ = zr.Close()
			if zerr != nil {
				t.Fatalf("zlib read for %08x: %v", tag, zerr)
			}
		} else {
			data = comp
		}
		want, ok := origTables[tag]
		if !ok {
			t.Errorf("unknown table %08x", tag)
		} else if !bytes.Equal(data, want) {
			t.Errorf("table %08x content mismatch (got %d want %d)", tag, len(data), len(want))
		}
		seen[tag] = true
	}
	if len(seen) != len(origTables) {
		t.Errorf("missing tables: got %d want %d", len(seen), len(origTables))
	}
	if _, err := encodeWOFF([]byte("short")); err == nil {
		t.Error("expected error for short font")
	}
	bad := make([]byte, 12+16)
	binary.BigEndian.PutUint16(bad[4:6], 1)
	binary.BigEndian.PutUint32(bad[12+8:12+12], 999999) // offset out of range
	binary.BigEndian.PutUint32(bad[12+12:12+16], 10)
	binary.BigEndian.PutUint32(bad[12:16], 'T')
	if _, err := encodeWOFF(bad); err == nil {
		t.Error("expected error for out-of-range table")
	}

	e.assets.initCSSJS()
	common := string(e.assets.commonCSS)
	if !strings.Contains(common, `font-family:"FZB"`) || !strings.Contains(common, `font-family:"NZBZ"`) || !strings.Contains(common, `font-family:"jnt"`) {
		t.Error("font faces missing from common CSS")
	}
	if strings.Count(common, "data:font/woff;base64,") < 3 {
		t.Errorf("expected 3 inlined woff fonts, got %d", strings.Count(common, "data:font/woff;base64,"))
	}
	if strings.Contains(common, "MapleMono-NF-Regular.ttf") {
		t.Error("MapleMono ttf should not be referenced as relative url")
	}
	if strings.Contains(common, "url(./font/") || strings.Contains(common, "url(\"./font/") {
		t.Error("relative font URLs remain in common css")
	}
	index := string(e.assets.indexCSS)
	if strings.Contains(index, `url("../img/default_bg.jpg")`) {
		t.Error("relative background url remains in index css")
	}
	if len(e.assets.echartsJS) < 500*1024 {
		t.Errorf("echarts bundle not embedded: %d bytes", len(e.assets.echartsJS))
	}
	if strings.Contains(strings.ToLower(string(e.assets.echartsJS)), "</script") {
		t.Error("echarts bundle must not contain closing script tag")
	}
	if e.assets.icon("../evil.svg") != "" || e.assets.icon("/etc/passwd") != "" || e.assets.icon(`a\b.svg`) != "" {
		t.Error("icon path traversal should be rejected")
	}
	if !strings.HasPrefix(string(e.assets.icon("bot-online-status/11.png")), "data:image/png;base64,") {
		t.Error("nested icon path should resolve")
	}
	if !strings.HasPrefix(string(e.assets.icon("system.svg")), "data:image/svg+xml;base64,") {
		t.Error("icon data URI missing")
	}
	if !strings.HasPrefix(e.assets.defaultAvatarURI(), "data:image/jpeg;base64,") {
		t.Error("default avatar data URI missing")
	}
	if files := e.assets.bgFiles(); len(files) < 2 {
		t.Errorf("embedded bg files = %v", files)
	}
}

func TestNetworkTestsAndColours(t *testing.T) {
	if !strings.Contains(string(statusSpan(200)), "#188038") || !strings.Contains(string(statusSpan(200)), ">200<") {
		t.Errorf("status 200 = %q", statusSpan(200))
	}
	if !strings.Contains(string(statusSpan(302)), "#FF9800") || !strings.Contains(string(statusSpan(404)), "#F44336") || !strings.Contains(string(statusSpan(500)), "#9C27B0") || !strings.Contains(string(statusSpan(100)), "#03A9F4") {
		t.Error("status colour thresholds wrong")
	}
	if !strings.Contains(string(delaySpan(500)), "#188038") || !strings.Contains(string(delaySpan(501)), "#d68100") || !strings.Contains(string(delaySpan(2000)), "#d68100") || !strings.Contains(string(delaySpan(2001)), "#F44336") {
		t.Error("delay colour thresholds wrong")
	}
	if !strings.Contains(string(errorSpan("Timeout")), "#F44336") || !strings.Contains(string(errorSpan("Timeout")), "Timeout") {
		t.Errorf("errorSpan = %q", errorSpan("Timeout"))
	}

	var hits atomic.Int64
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(200)
		_, _ = w.Write([]byte("ok"))
	}))
	defer okSrv.Close()
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(503)
	}))
	defer errSrv.Close()
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(400 * time.Millisecond):
		case <-r.Context().Done():
		}
	}))
	defer slowSrv.Close()

	e := newTestEngine(t)
	e.psCache = ykit.NewCache(8)
	ps := PSTestConfig{
		Show: "true",
		List: []SiteConfig{
			{Name: "OK", URL: okSrv.URL},
			{Name: "Err", URL: errSrv.URL},
			{Name: "Slow", URL: slowSrv.URL},
			{Name: "Refused", URL: "http://127.0.0.1:1"},
		},
		Timeout:   150,
		ConcurNum: 2,
	}
	items := e.networkTests(ps, false)
	if len(items) != 4 {
		t.Fatalf("items = %d", len(items))
	}
	if items[0].Name != "OK" || !strings.Contains(string(items[0].Status), "#188038") || !strings.Contains(string(items[0].Status), ">200<") || !strings.Contains(string(items[0].Delay), "ms</span>") {
		t.Errorf("ok item = %+v", items[0])
	}
	if !strings.Contains(string(items[1].Status), "#9C27B0") || !strings.Contains(string(items[1].Status), ">503<") {
		t.Errorf("503 item = %+v", items[1])
	}
	if !strings.Contains(string(items[2].Delay), "Timeout") || !strings.Contains(string(items[2].Delay), "#F44336") || !strings.Contains(string(items[2].Status), ">-<") {
		t.Errorf("timeout item = %+v", items[2])
	}
	if !strings.Contains(string(items[3].Delay), "Error") || !strings.Contains(string(items[3].Status), ">-<") {
		t.Errorf("refused item = %+v", items[3])
	}
	firstHits := hits.Load()
	items2 := e.networkTests(ps, false)
	if len(items2) != 4 || hits.Load() != firstHits {
		t.Errorf("psTest cache not used: hits %d -> %d", firstHits, hits.Load())
	}

	// show=pro hidden for non-pro; visible for pro.
	proPS := ps
	proPS.Show = "pro"
	if got := e.networkTests(proPS, false); got != nil {
		t.Errorf("pro-only psTest should be nil for non-pro, got %d", len(got))
	}
	if got := e.networkTests(proPS, true); len(got) != 4 {
		t.Errorf("pro psTest for pro = %d", len(got))
	}
	offPS := ps
	offPS.Show = "false"
	if got := e.networkTests(offPS, false); got != nil {
		t.Error("psTest show=false should be nil")
	}
	emptyPS := ps
	emptyPS.List = nil
	if got := e.networkTests(emptyPS, false); got != nil {
		t.Error("empty list should be nil")
	}

	if got := classifyNetError(fmt.Errorf("connection reset by peer")); got != "Econnreset" {
		t.Errorf("classify reset = %q", got)
	}
	if got := classifyNetError(fmt.Errorf("weird error")); got != "Error" {
		t.Errorf("classify generic = %q", got)
	}
}

func samplePanelData() *PanelData {
	cfg := DefaultStateConfig()
	cpuPer, cpuColor := ResourceCircle(0.23, "#84A0DF")
	ramPer, ramColor := ResourceCircle(0.87, "#2EC272")
	goPer, goColor := ResourceCircle(0.05, "#8070F9")
	swapPer, swapColor := ResourceCircle(0.4, "#84A0DF")
	return &PanelData{
		BotStatusList: []BotCard{{
			AvatarPath: template.URL("data:image/jpeg;base64,/9j/4AAQ"),
			Nickname:   "椰奶",
			Status:     11,
			BotVersion: "wzai",
			Platform:   "onebotv11",
			BotRunTime: "0天01:02:03",
			CountContacts: []IconValue{
				{Icon: "friend", Value: fmtCountHTML(12, "好友")},
				{Icon: "group", Value: fmtCountHTML(3, "群组")},
				{Icon: "groupMember", Value: ""},
			},
			MessageCount: []IconValue{
				{Icon: "sent", Value: fmtCountHTML(5, "发")},
				{Icon: "recv", Value: fmtCountHTML(7, "收")},
				{Icon: "screenshot", Value: fmtCountHTML(2, "图片")},
			},
		}},
		OtherInfo: OtherInfoView{
			OSInfo:    InfoLine{Main: "windows", Secondary: "Windows 11 Pro"},
			Hostname:  InfoLine{Main: "host-pc"},
			SysTime:   InfoLine{Main: "1天 01:01:01", Secondary: "01/02 03:04:05"},
			PluginNum: InfoLine{Main: "3 plugins", Secondary: "1 adapters"},
		},
		VisualData: []ResourceCard{
			{Title: "CPU", Inner: "23%", Percentage: CircleStyle{Per: cpuPer, Color: cpuColor}, Info: []ResourceInfo{
				{Title: "处理器型号", Value: `Intel Core i7 <test> & "quoted"`, Icon: "cpu-model.svg"},
				{Title: "核心 / 线程 / 频率", Value: "8核 16线程 3.6GHz", Icon: "cpu-core.svg"},
			}},
			{Title: "RAM", Inner: "87%", Percentage: CircleStyle{Per: ramPer, Color: ramColor}, Info: []ResourceInfo{
				{Title: "内存频率", Value: "", Icon: "ram-frequency.svg"},
				{Title: "内存用量", Value: "13.92 GB / 16.00 GB", Used: "13.92 GB", Total: "16.00 GB", Icon: "ram-usage.svg"},
			}},
			{Title: "SWAP", Inner: "40%", Percentage: CircleStyle{Per: swapPer, Color: swapColor}, Info: []ResourceInfo{
				{Title: "可用空间", Value: "6.00 GB", Icon: "swap-free.svg"},
				{Title: "交换空间用量", Value: "4.00 GB / 10.00 GB", Used: "4.00 GB", Total: "10.00 GB", Icon: "swap-usage.svg"},
			}},
			{Title: "Go", Inner: "5%", Percentage: CircleStyle{Per: goPer, Color: goColor}, Info: []ResourceInfo{
				{Title: "Go 版本", Value: runtime.Version(), Icon: "node-version.svg"},
				{Title: "进程内存（RSS / 堆总量 / 堆已用）", Value: "100.00 MB / 200.00 MB / 50.00 MB", Icon: "node-memory.svg"},
			}},
		},
		Disks: DisksView{
			DisksSize: []DiskItem{{
				Mount: "C:", Used: "100.00 GB", Size: "500.00 GB", Available: "400.00 GB", Type: "NTFS", Use: 20,
				Color: "var(--low-color)", Per: DiskCircle(20),
				BarStyle: template.CSS("width: 20%;background: var(--low-color);"),
				DotStyle: template.CSS("background: var(--low-color);"),
			}},
			DisksIo: &DiskIOView{Read: "1.00 KB", Write: "2.00 MB", Total: "2.00 MB"},
		},
		Network: NetworkView{
			Speed: &NetworkSpeedView{
				Iface:   "全部网卡",
				Speed:   SpeedView{Upload: SizePart{Size: "1.00", Suffix: " KB"}, Download: SizePart{Size: "2.00", Suffix: " MB"}},
				Traffic: &TrafficView{Upload: SizePart{Size: "1.00", Suffix: " MB"}, Download: SizePart{Size: "2.00", Suffix: " GB"}},
			},
			PSTest: []PSItem{
				{Name: "Baidu", Status: statusSpan(200), Delay: delaySpan(123)},
				{Name: "Bad", Status: errorSpan("-"), Delay: errorSpan("Timeout")},
			},
		},
		Redis: &RedisView{
			RedisVersion: "7.2.4", Uptime: "1天 01:01:01", MemoryUsage: "10.00%",
			UsedMemoryHuman: "1.00M", UsedMemoryPeakHuman: "2.00M", ConnectedClients: "5",
			BlockedClients: "1", TotalCommands: "12,345", Maxmemory: "10.00 MB",
			Keyspace: []RedisKeyRow{{DB: "db0", Keys: "5", Expires: "0", AvgTTL: "0"}},
		},
		ProcessLoad: &ProcessView{
			All: 120, Running: 3, Blocked: 1, Sleeping: 100, Unknown: 16, Order: "mem",
			List: []ProcRow{
				{Name: "node", PID: "123", CPU: "1.5%", Mem: "100.00 MB", State: "running"},
				{Name: "evil <script>alert(1)</script>", PID: "456", CPU: "0.0%", Mem: "1.00 MB", State: "sleeping"},
				{IsHR: true},
				{Name: "redis-server(2)", PID: "789,790", CPU: "0.5%", Mem: "20.00 MB", State: "sleeping"},
			},
		},
		FastFetch: []FastFetchItem{
			{Icon: &FastFetchIcon{Color: "#6670F6", Icon: "▣"}, Key: "操作系统", Value: "Windows 11 Pro"},
			{Icon: &FastFetchIcon{Color: "#7C92CE", Icon: "◎"}, Key: "Go 运行时", Value: runtime.Version()},
		},
		Style:      cfg.Style,
		ConfigMap:  cfg.JSConfig(),
		ChartData:  sampleChartData(),
		HasChart:   true,
		Copyright:  template.HTML(`Created By <span class="version">wzai</span> &amp; Yenai-Plugin<span class="version">v2.1.1</span><br>Ported from Yenai-Plugin v2.1.1 for wzai &amp; Go <span class="version">go1.27</span>`),
		Time:       "2026-12-30 12:00:00",
		Background: Background{PreviewURI: "data:image/jpeg;base64,/9j/4AAQ", Original: []byte{0xFF, 0xD8, 0xFF, 0xD9}, Mime: "image/jpeg"},
	}
}

func sampleChartData() ChartData {
	c := newChartData()
	ts1, ts2 := float64(1700000000000), float64(1700000060000)
	c.Network.Upload = []ChartPoint{{ts1, 1024}, {ts2, 2048}}
	c.Network.Download = []ChartPoint{{ts1, 4096}, {ts2, 8192}}
	c.DisksIO.ReadSpeed = []ChartPoint{{ts1, 100}, {ts2, 200}}
	c.DisksIO.WriteSpeed = []ChartPoint{{ts1, 300}, {ts2, 400}}
	c.CPU = []ChartPoint{{ts1, 12.5}, {ts2, 23.5}}
	c.RAM = []ChartPoint{{ts1, 1000}, {ts2, 2000}}
	return c
}

func TestRenderStatusHTMLFull(t *testing.T) {
	e := newTestEngine(t)
	data := samplePanelData()
	html, err := e.RenderStatusHTML(data)
	if err != nil {
		t.Fatalf("render status: %v", err)
	}
	mustContain := []string{
		`data-boxInfo="系统信息"`, `data-boxInfo="主硬件"`, `data-boxInfo="磁盘"`, `data-boxInfo="网络"`,
		`data-boxInfo="redis"`, `data-boxInfo="进程负载"`, `data-boxInfo='FastFetch'`,
		`class="copyright"`, `id="container"`, `id="Chart"`, `class="chartBox"`, `chartRange`, `chartUnit`,
		`class="botInfo"`, `class="avatar-box"`, `onlineStatus`, `data:image/png;base64,`,
		`class="mainHardware"`, `data-num="23%"`, `stroke="var(--low-color)"`, `stroke-dashoffset:`,
		`class="HardDisk_li"`, `class="disk-io"`, `class="networkInfo"`, `class="psTest"`, `class="site-row"`,
		`class="redisMemory"`, `class="keyspace"`, `class="process"`, `class='box fastFetch'`,
		`class="result-badge status-badge"`, `class="result-badge latency-badge"`,
		`<span class="suffix">好友</span>`, `<span class="suffix">图片</span>`,
		`Ported from Yenai-Plugin v2.1.1 for wzai`,
		`var chartData = {`, `"network":{"upload":[[1700000000000,1024]`, `"readSpeed"`, `"cpu"`, `"ram"`,
		`var Config = {`, `"progressBarColor"`, `"chartsCfg"`,
		`echarts`, `data:font/woff;base64,`, `data:image/svg+xml;base64,`, `data:image/jpeg;base64,`,
		`style="stroke-dashoffset:`, `background-image:url("data:image/jpeg;base64,`,
		`class="iface-note"`, `全部网卡`, `class="uploadVolume"`, `class="downloadVolume"`,
		`class="resource-heading"`, `background: var(--low-color);`,
	}
	for _, s := range mustContain {
		if s == "" {
			continue
		}
		if !strings.Contains(html, s) {
			t.Errorf("rendered HTML missing %q", s)
		}
	}
	forbidden := []string{"{{", "}}", "ZgotmplZ", "{{each", "{{@", "$value", "<script>alert(1)</script>", "{{extend", "{{block", `src="state/`, `src="common/`, `url("../`, `url(./`, `<link rel="stylesheet"`}
	for _, s := range forbidden {
		if s == "}}" {
			continue // JS/CSS object closings naturally contain "}}"
		}
		if strings.Contains(html, s) {
			t.Errorf("rendered HTML contains forbidden %q", s)
		}
	}
	if !strings.Contains(html, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Error("process name was not HTML escaped")
	}
	if n := strings.Count(html, "data:image/svg+xml;base64,"); n < 20 {
		t.Errorf("expected many inlined SVG icons, got %d", n)
	}
	if !strings.Contains(html, "Intel Core i7 &lt;test&gt; &amp; &#34;quoted&#34;") {
		t.Error("resource value escaping wrong")
	}
	// The whole screenshot request must fit the host's 8 MiB envelope limit.
	t.Logf("status html size: %d bytes", len(html))
	const limit = 8 << 20
	req := ykit.ScreenshotRequest{HTML: html, Width: 1120, Height: 800, FullPage: true, Type: "jpeg", Quality: 90, WaitUntil: "load", TimeoutSeconds: 30}
	rawReq, _ := json.Marshal(map[string]any{"method": "host.screenshot", "payload": req})
	if len(rawReq) >= limit {
		t.Errorf("screenshot request payload %d bytes exceeds limit %d", len(rawReq), limit)
	}
	if len(html) > 7_800_000 {
		t.Errorf("status HTML unexpectedly large: %d bytes", len(html))
	}

	// Rendering must be repeatable.
	html2, err := e.RenderStatusHTML(samplePanelData())
	if err != nil || html2 != html {
		t.Errorf("second render differs (err=%v, len %d vs %d)", err, len(html2), len(html))
	}
}

func TestRenderStatusHTMLWithRealBackgroundFitsHostLimit(t *testing.T) {
	e := newTestEngine(t)
	data := samplePanelData()
	bg := e.resolveBackground(StyleConfig{Backdrop: "", BackdropDefault: "2.jpg"})
	if !strings.HasPrefix(bg.PreviewURI, "data:image/jpeg;base64,") || len(bg.Original) == 0 {
		t.Fatalf("real background not resolved: preview=%.30q orig=%d", bg.PreviewURI, len(bg.Original))
	}
	data.Background = bg
	html, err := e.RenderStatusHTML(data)
	if err != nil {
		t.Fatal(err)
	}
	rawReq, _ := json.Marshal(ykit.ScreenshotRequest{HTML: html, Width: 1050, Height: 800, FullPage: true, Type: "jpeg", Quality: 90, WaitUntil: "load", TimeoutSeconds: 30})
	if len(rawReq) >= 8<<20 {
		t.Errorf("screenshot payload with real background exceeds host limit: %d bytes", len(rawReq))
	}
	if len(rawReq) > 7_600_000 {
		t.Errorf("screenshot payload with real background is unexpectedly close to limit: %d bytes", len(rawReq))
	}
	if !strings.Contains(html, `background-image:url("data:image/jpeg;base64,`) {
		t.Error("backdrop CSS missing in real background render")
	}
	if len(bg.PreviewURI) > 1_500_000 {
		t.Errorf("background preview too large: %d", len(bg.PreviewURI))
	}
}

func TestRenderStatusOptionalSectionsAndPSTestFallback(t *testing.T) {
	e := newTestEngine(t)
	data := samplePanelData()
	data.Redis = nil
	data.ProcessLoad = nil
	data.FastFetch = nil
	data.Network.Speed = nil
	data.Network.PSTest = nil
	data.Disks.DisksSize = nil
	data.Disks.DisksIo = nil
	data.VisualData = nil
	data.HasChart = false
	data.ChartData = newChartData()
	data.Background = Background{PreviewURI: "data:image/jpeg;base64,/9j/4AAQ"}
	html, err := e.RenderStatusHTML(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, absent := range []string{`data-boxInfo="redis"`, `data-boxInfo="进程负载"`, `data-boxInfo='FastFetch'`, `data-boxInfo="网络"`, `data-boxInfo="磁盘"`, `id="Chart"`, `class="chartBox"`} {
		if strings.Contains(html, absent) {
			t.Errorf("optional section unexpectedly rendered: %q", absent)
		}
	}
	if !strings.Contains(html, `var chartData = null;`) {
		t.Error("chartData should be null when no chart")
	}
	if strings.Contains(html, "{{") || strings.Contains(html, "ZgotmplZ") {
		t.Error("template artefacts in minimal render")
	}
	// Redis "physical usage" branch when maxmemory is empty.
	data.Redis = &RedisView{RedisVersion: "7.0", Uptime: "0天 00:01:00", MemoryUsage: "1.00%", UsedMemoryHuman: "1.00M", UsedMemoryPeakHuman: "2.00M", ConnectedClients: "1", BlockedClients: "0", TotalCommands: "1"}
	html, err = e.RenderStatusHTML(data)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(html, "物理占用 1.00%") || strings.Contains(html, "内存上限") {
		t.Error("redis physical-usage branch wrong")
	}
}

func TestRenderMonitorHTML(t *testing.T) {
	e := newTestEngine(t)
	now := time.Now()
	mon := e.Monitor()
	mon.record(now.Add(-60*time.Second), &NetSample{Iface: "eth0", RxSec: 1024, TxSec: 2048, RxBytes: 10000, TxBytes: 20000, Valid: true}, &DiskSample{ReadSec: 100, WriteSec: 200, Valid: true}, 12.5, true, 4096, 60)
	mon.record(now, &NetSample{Iface: "eth0", RxSec: 4096, TxSec: 8192, RxBytes: 50000, TxBytes: 60000, Valid: true}, &DiskSample{ReadSec: 300, WriteSec: 400, Valid: true}, 23.5, true, 8192, 60)

	html, bg, chart, err := e.RenderMonitorHTML()
	if err != nil {
		t.Fatalf("render monitor: %v", err)
	}
	for _, s := range []string{
		"椰奶监控", "CPU &amp; RAM", `id="cpu"`, `id="ram"`, `id="network"`, `id="disksIO"`,
		`var chartData = {`, `"network":{"upload":`, `"readSpeed"`, `"writeSpeed"`, `"ram"`, `"cpu"`,
		`echarts`, `data:font/woff;base64,`, `class="copyright"`, `Ported from Yenai-Plugin v2.1.1 for wzai`,
		`background-image:url("data:image/`,
	} {
		if !strings.Contains(html, s) {
			t.Errorf("monitor HTML missing %q", s)
		}
	}
	for _, s := range []string{"{{", "ZgotmplZ", "{{@", "{{each"} {
		if strings.Contains(html, s) {
			t.Errorf("monitor HTML contains forbidden %q", s)
		}
	}
	if len(chart.CPU) != 2 || len(chart.Network.Upload) != 2 || len(chart.DisksIO.ReadSpeed) != 2 || len(chart.RAM) != 2 {
		t.Errorf("monitor series wrong: %+v", chart)
	}
	if bg.PreviewURI == "" || len(bg.Original) == 0 {
		t.Error("monitor background not resolved")
	}
	rawReq, _ := json.Marshal(ykit.ScreenshotRequest{HTML: html, Width: 840, FullPage: true, Type: "jpeg"})
	if len(rawReq) >= 8<<20 {
		t.Errorf("monitor screenshot request too large: %d", len(rawReq))
	}

	// Fresh engine (no samples) hides all charts but still renders.
	e2 := newTestEngine(t)
	html2, _, _, err := e2.RenderMonitorHTML()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(html2, `id="cpu"`) || strings.Contains(html2, `id="network"`) {
		t.Error("empty monitor should not render chart divs")
	}
	if !strings.Contains(html2, "椰奶监控") || !strings.Contains(html2, `var chartData = {"network"`) {
		t.Error("empty monitor page content wrong")
	}
}

func TestBackgroundRemoteFallbackAndOrig(t *testing.T) {
	var imgBuf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			img.Set(x, y, color.RGBA{uint8(x * 30), uint8(y * 30), 100, 255})
		}
	}
	if err := jpeg.Encode(&imgBuf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(imgBuf.Bytes())
	}))
	defer server.Close()
	failServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusInternalServerError)
	}))
	defer failServer.Close()

	e := newTestEngine(t)
	bg := e.resolveBackground(StyleConfig{Backdrop: server.URL, BackdropDefault: "random"})
	if !strings.HasPrefix(bg.PreviewURI, "data:image/jpeg;base64,") {
		t.Errorf("remote preview = %.40q", bg.PreviewURI)
	}
	if !bytes.Equal(bg.Original, imgBuf.Bytes()) || bg.Mime != "image/jpeg" {
		t.Errorf("remote original not kept: len=%d mime=%q", len(bg.Original), bg.Mime)
	}
	// Cached: closing server still resolves from cache.
	server.Close()
	bgCached := e.resolveBackground(StyleConfig{Backdrop: server.URL, BackdropDefault: "random"})
	if !bytes.Equal(bgCached.Original, imgBuf.Bytes()) {
		t.Error("background cache not used")
	}

	bgFail := e.resolveBackground(StyleConfig{Backdrop: failServer.URL, BackdropDefault: "1.jpg"})
	orig1, _, ok := e.assets.bgOriginal("1.jpg")
	if !ok || !bytes.Equal(bgFail.Original, orig1) || !strings.HasPrefix(bgFail.PreviewURI, "data:image/") {
		t.Errorf("fallback to 1.jpg failed: len=%d preview=%.30q", len(bgFail.Original), bgFail.PreviewURI)
	}
	bgFalse := e.resolveBackground(StyleConfig{Backdrop: "false", BackdropDefault: "missing.jpg"})
	if len(bgFalse.Original) == 0 || !strings.HasPrefix(bgFalse.PreviewURI, "data:image/") {
		t.Error("backdrop=false / missing default should fall back to embedded bg")
	}
	bgEmpty := e.resolveBackground(StyleConfig{Backdrop: "", BackdropDefault: "random"})
	if len(bgEmpty.Original) == 0 || !strings.HasPrefix(bgEmpty.PreviewURI, "data:image/") {
		t.Error("empty backdrop random fallback failed")
	}
	bgRandom := e.resolveBackground(StyleConfig{Backdrop: "", BackdropDefault: "random"})
	if len(bgRandom.Original) == 0 {
		t.Error("random fallback failed")
	}

	// orig cache TTL / keyed lookup / eviction.
	c := newOrigCache(4, 2*time.Hour)
	ev := &ykit.Event{Kind: "message", MessageType: "group", Adapter: "onebotv11", BotID: "1", GroupID: "9", UserID: "2", MessageID: "cmd1"}
	c.Remember(ev, "reply1", Background{Original: []byte{0xFF, 0xD8, 0xFF, 0xD9}, Mime: "image/jpeg"})
	q1 := &ykit.Event{GroupID: "9", Adapter: "onebotv11", BotID: "1", QuoteID: "reply1"}
	if got := c.Lookup(q1); got == nil || len(got.data) != 4 {
		t.Error("quote lookup by reply id failed")
	}
	q2 := &ykit.Event{GroupID: "9", Adapter: "onebotv11", BotID: "1", QuoteID: "cmd1"}
	if got := c.Lookup(q2); got == nil {
		t.Error("quote lookup by command message id failed")
	}
	q3 := &ykit.Event{GroupID: "9", Adapter: "onebotv11", BotID: "1", QuoteID: "unknown"}
	if got := c.Lookup(q3); got != nil {
		t.Error("unknown quote should not find an image")
	}
	noQuote := &ykit.Event{GroupID: "9", Adapter: "onebotv11", BotID: "1"}
	if got := c.Lookup(noQuote); got == nil {
		t.Error("session recent lookup failed")
	}
	otherSession := &ykit.Event{GroupID: "10", Adapter: "onebotv11", BotID: "1"}
	if got := c.Lookup(otherSession); got != nil {
		t.Error("other session should not see the image")
	}
	cShort := newOrigCache(10, 15*time.Millisecond)
	cShort.Remember(ev, "r", Background{Original: []byte{1}, Mime: "image/jpeg"})
	time.Sleep(30 * time.Millisecond)
	if got := cShort.Lookup(noQuote); got != nil {
		t.Error("expired orig cache entry still returned")
	}
	// Eviction keeps map bounded.
	cSmall := newOrigCache(3, time.Hour)
	for i := 0; i < 10; i++ {
		e := &ykit.Event{GroupID: fmt.Sprintf("g%d", i), Adapter: "a", BotID: "b", MessageID: fmt.Sprintf("m%d", i)}
		cSmall.Remember(e, "", Background{Original: []byte{byte(i)}, Mime: "image/jpeg"})
	}
	if cSmall.Len() > 3 {
		t.Errorf("orig cache len = %d > 3", cSmall.Len())
	}
	// nil-safe
	var nilCache *origCache
	nilCache.Remember(ev, "", Background{})
	if nilCache.Lookup(ev) != nil || nilCache.Len() != 0 {
		t.Error("nil orig cache should be safe")
	}
}

func TestRedisRESPAndParsing(t *testing.T) {
	info := "# Server\r\nredis_version:7.2.4\r\nuptime_in_seconds:90061\r\n" +
		"# Clients\r\nconnected_clients:5\r\nblocked_clients:1\r\n" +
		"# Memory\r\nused_memory:1048576\r\nused_memory_human:1.00M\r\nused_memory_peak_human:2.00M\r\n" +
		"# Stats\r\ntotal_commands_processed:12345\r\n" +
		"# Keyspace\r\ndb1:keys=2,expires=1,avg_ttl=30\r\ndb0:keys=5,expires=0,avg_ttl=0\r\n"

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("cannot listen: %v", err)
	}
	defer ln.Close()
	served := make(chan struct{})
	go func() {
		defer close(served)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		br := bufio.NewReader(conn)
		for i := 0; i < 2; i++ {
			// Read one RESP array command (3 lines is enough for our INFO/CONFIG commands).
			line, err := br.ReadString('\n')
			if err != nil || !strings.HasPrefix(line, "*") {
				return
			}
			var n int
			fmt.Sscanf(strings.TrimSpace(line[1:]), "%d", &n)
			for j := 0; j < n; j++ {
				hdr, err := br.ReadString('\n')
				if err != nil {
					return
				}
				var ln int
				fmt.Sscanf(strings.TrimSpace(hdr[1:]), "%d", &ln)
				buf := make([]byte, ln+2)
				if _, err := io.ReadFull(br, buf); err != nil {
					return
				}
			}
			if i == 0 {
				_, _ = fmt.Fprintf(conn, "$%d\r\n%s\r\n", len(info), info)
			} else {
				_, _ = conn.Write([]byte("*2\r\n$9\r\nmaxmemory\r\n$8\r\n10485760\r\n"))
			}
		}
	}()

	e := newTestEngine(t)
	cfg := DefaultStateConfig()
	cfg.ShowRedisInfo = "true"
	cfg.RedisAddr = ln.Addr().String()
	rv := e.collectRedis(cfg, false)
	<-served
	if rv == nil {
		t.Fatal("collectRedis returned nil")
	}
	if rv.RedisVersion != "7.2.4" || rv.Uptime != "1天 01:01:01" || rv.MemoryUsage != "10.00%" || rv.TotalCommands != "12,345" || rv.Maxmemory != "10.00 MB" || rv.ConnectedClients != "5" || rv.BlockedClients != "1" {
		t.Errorf("redis view = %+v", rv)
	}
	if len(rv.Keyspace) != 2 || rv.Keyspace[0].DB != "db0" || rv.Keyspace[0].Keys != "5" || rv.Keyspace[1].DB != "db1" || rv.Keyspace[1].Expires != "1" || rv.Keyspace[1].AvgTTL != "30" {
		t.Errorf("keyspace = %+v", rv.Keyspace)
	}

	// Disabled / unconfigured / unreachable cases return nil quickly.
	cfgOff := cfg
	cfgOff.ShowRedisInfo = "false"
	if e.collectRedis(cfgOff, false) != nil {
		t.Error("show_redis_info false should return nil")
	}
	cfgEmpty := cfg
	cfgEmpty.RedisAddr = ""
	if e.collectRedis(cfgEmpty, false) != nil {
		t.Error("empty redis_addr should return nil")
	}
	cfgBad := cfg
	cfgBad.RedisAddr = "127.0.0.1:1"
	start := time.Now()
	if e.collectRedis(cfgBad, false) != nil {
		t.Error("unreachable redis should return nil")
	}
	if time.Since(start) > 3*time.Second {
		t.Errorf("unreachable redis took too long: %s", time.Since(start))
	}
	cfgPro := cfg
	cfgPro.ShowRedisInfo = "pro"
	if e.collectRedis(cfgPro, false) != nil {
		t.Error("show_redis_info pro should hide for non-pro")
	}

	if got := parseRedisInfo("# Server\r\nredis_version:1\r\n", 0); got != nil {
		t.Error("incomplete INFO should return nil")
	}
	// maxmemory 0 -> physical usage and empty Maxmemory.
	rv2 := parseRedisInfo(info, 0)
	if rv2 == nil || rv2.Maxmemory != "" || !strings.HasSuffix(rv2.MemoryUsage, "%") {
		t.Errorf("maxmemory 0 parse = %+v", rv2)
	}
}

func TestProcessCollectionAndMatching(t *testing.T) {
	if got := collectProcesses(ProcessLoadConfig{Show: "false"}, false); got != nil {
		t.Error("process show=false should be nil")
	}
	if got := collectProcesses(ProcessLoadConfig{Show: "pro"}, false); got != nil {
		t.Error("process show=pro should be nil for non-pro")
	}
	cfg := DefaultStateConfig().ProcessLoad
	cfg.ShowMax.ShowNum = 3
	view := collectProcesses(cfg, false)
	if view == nil {
		t.Fatal("collectProcesses returned nil")
	}
	if view.All <= 0 || view.Order != "mem" {
		t.Errorf("process view totals/order = %+v", view)
	}
	if len(view.List) == 0 {
		t.Error("process list is empty")
	}
	rows := 0
	for _, r := range view.List {
		if r.IsHR {
			continue
		}
		rows++
		if r.Name == "" || r.PID == "" || !strings.HasSuffix(r.CPU, "%") || r.Mem == "" {
			t.Errorf("bad process row: %+v", r)
		}
	}
	if rows == 0 {
		t.Error("no process rows rendered")
	}
	if !processNameMatches("node.exe", "node") || !processNameMatches("node", "node") || processNameMatches("node", "redis") {
		t.Error("processNameMatches wrong")
	}
	if !processCommandMatches("/usr/bin/node app.js", "/usr/bin/node app.js") || processCommandMatches("x", "y") {
		t.Error("processCommandMatches wrong")
	}
	if normalizeProcState("running") != "running" || normalizeProcState("sleeping") != "sleeping" || normalizeProcState("disk-sleep") != "blocked" || normalizeProcState("zombie") != "unknown" {
		t.Error("normalizeProcState wrong")
	}
}

func TestMonitorRecordAndHistory(t *testing.T) {
	m := NewMonitor(MonitorConfig{Open: false, Interval: time.Second, SaveNumber: 3}, nil)
	if m.IsRunning() {
		t.Error("monitor should not run before Start")
	}
	m.Start() // Open false -> no goroutine
	if m.IsRunning() {
		t.Error("monitor with open=false must not start")
	}
	base := time.Now()
	for i := 0; i < 5; i++ {
		m.record(base.Add(time.Duration(i)*time.Second),
			&NetSample{Iface: "eth0", RxSec: float64(100 * i), TxSec: float64(50 * i), RxBytes: uint64(1000 * i), TxBytes: uint64(500 * i), Valid: true},
			&DiskSample{ReadSec: float64(10 * i), WriteSec: float64(20 * i), Valid: true},
			float64(i*10), true, uint64(1000*i), 3)
	}
	snap := m.Snapshot()
	if len(snap.Chart.CPU) != 3 || len(snap.Chart.RAM) != 3 || len(snap.Chart.Network.Upload) != 3 || len(snap.Chart.Network.Download) != 3 || len(snap.Chart.DisksIO.ReadSpeed) != 3 || len(snap.Chart.DisksIO.WriteSpeed) != 3 {
		t.Errorf("history cap not applied: %+v", snap.Chart)
	}
	lastCPU := snap.Chart.CPU[len(snap.Chart.CPU)-1]
	if lastCPU[1] != 40 || lastCPU[0] != float64(base.Add(4*time.Second).UnixMilli()) {
		t.Errorf("last cpu point = %v", lastCPU)
	}
	if snap.CPUPercent != 40 || !snap.CPUValid || snap.RAMActive != 4000 || snap.Network == nil || snap.Network.RxSec != 400 || snap.Disk == nil || snap.Disk.WriteSec != 80 {
		t.Errorf("snapshot = %+v", snap)
	}
	// Deep copy: mutating snapshot doesn't affect monitor.
	snap.Chart.CPU[0][1] = 999
	if m.ChartSnapshot().CPU[0][1] == 999 {
		t.Error("snapshot chart not deep copied")
	}
	// Invalid sample clears network / disk.
	m.record(base.Add(10*time.Second), nil, nil, 0, false, 0, 3)
	snap2 := m.Snapshot()
	if snap2.Network != nil || snap2.Disk != nil {
		t.Error("invalid network/disk samples should clear current values")
	}
	// nil monitor safe.
	var nm *Monitor
	nm.Sample()
	nm.EnsureFresh()
	if nm.IsRunning() || nm.ChartSnapshot().CPU == nil {
		t.Error("nil monitor helpers wrong")
	}
	if got := MonitorFallbackText(newChartData()); !strings.Contains(got, "暂无采样数据") {
		t.Errorf("monitor fallback empty = %q", got)
	}
	if got := MonitorFallbackText(sampleChartData()); !strings.Contains(got, "截图失败") || !strings.Contains(got, "CPU 2") {
		t.Errorf("monitor fallback = %q", got)
	}
}

func TestFallbackAndDebugText(t *testing.T) {
	data := samplePanelData()
	text := StatusFallbackText(data)
	for _, s := range []string{"椰奶状态（截图失败", "Bot: 椰奶", "系统: windows", "硬件: CPU 23%", "磁盘: C:", "网络(全部网卡)", "进程: 全部 120", "Top进程", "Redis: v7.2.4"} {
		if !strings.Contains(text, s) {
			t.Errorf("fallback text missing %q:\n%s", s, text)
		}
	}
	if !strings.Contains(StatusFallbackText(nil), "没有采集到数据") {
		t.Error("nil fallback wrong")
	}
	if got := StatusFallbackText(&PanelData{}); !strings.Contains(got, "椰奶状态（截图失败") {
		t.Error("empty data fallback wrong")
	}

	report := &DebugReport{
		TotalMS:   123.45,
		Modules:   []DebugModuleTiming{{Name: "ProcessLoad", MS: 80.5}, {Name: "CPU", MS: 10.0}},
		CPUUserMS: 12.3,
		CPUSysMS:  4.5,
		RSSBytes:  1024 * 1024 * 10,
		RSSDelta:  -1024 * 1024,
	}
	dbg := FormatDebugReport(report)
	for _, s := range []string{"椰奶状态 debug", "采集总耗时（不含渲染）：123.5 ms", "模块等待时间（并行，不累加）：", "ProcessLoad: 80.5 ms", "CPU: 10.0 ms", "进程 CPU 用时：用户 12.3 ms，系统 4.5 ms", "进程 RSS：10.00 MB（变化 -1.00 MB）"} {
		if !strings.Contains(dbg, s) {
			t.Errorf("debug text missing %q:\n%s", s, dbg)
		}
	}
	if strings.Index(dbg, "ProcessLoad") > strings.Index(dbg, "CPU:") {
		t.Error("debug modules should be sorted descending by duration")
	}
	if got := FormatDebugReport(nil); got != "椰奶状态 debug" {
		t.Errorf("nil debug report = %q", got)
	}
}

func TestCollectFullPanelSmoke(t *testing.T) {
	rt := ykit.NewRuntime(ykit.NewHostClient())
	defer rt.Host.Close()
	e := NewEngine(rt, os.DirFS("../../resources"))
	// Pre-populate the short-lived runtime info / contacts caches so the
	// smoke test does not wait for a host poll loop.
	e.runtimeInfoVal = &ykit.RuntimeInfo{
		Version:       "wzai 9.9.9",
		UptimeSeconds: 7200,
		Bots:          []ykit.RuntimeBot{{BotID: "123", Adapter: "onebotv11", Nickname: "椰奶", Online: true}},
		PluginCount:   4,
		Adapters:      json.RawMessage(`["onebotv11"]`),
	}
	e.runtimeInfoAt = time.Now()
	e.contactsCache.Set("onebotv11|123", contactCounts{}, time.Minute)

	cfg := DefaultStateConfig()
	cfg.PSTestSites.Show = "false"
	cfg.Monitor.Open = true
	cfg.Monitor.Interval = time.Hour
	cfg.ProcessLoad.ShowMax.ShowNum = 4
	cfg.Style.Backdrop = ""
	cfg.Style.BackdropDefault = "1.jpg"
	e.UpdateConfig(cfg)
	e.Monitor().Sample()

	ev := &ykit.Event{Kind: "message", Type: "message.group", MessageType: "group", Adapter: "onebotv11", BotID: "123", GroupID: "999", UserID: "200", MessageID: "smoke-1"}
	rt.Stats.IncRecv(ev)
	data := e.collect(context.Background(), ev, false, true)

	if len(data.BotStatusList) != 1 || data.BotStatusList[0].Nickname != "椰奶" || data.BotStatusList[0].Status != 11 || data.BotStatusList[0].Platform != "onebotv11" {
		t.Errorf("bot cards = %+v", data.BotStatusList)
	}
	if data.OtherInfo.Hostname.Main == "" || data.OtherInfo.PluginNum.Main != "4 plugins" || data.OtherInfo.PluginNum.Secondary != "1 adapters" {
		t.Errorf("other info = %+v", data.OtherInfo)
	}
	if !strings.Contains(string(data.Copyright), "Ported from Yenai-Plugin v2.1.1 for wzai") || !strings.Contains(string(data.Copyright), "wzai 9.9.9") {
		t.Errorf("copyright = %q", data.Copyright)
	}
	if len(data.VisualData) == 0 {
		t.Error("no hardware cards collected")
	}
	titles := map[string]bool{}
	for _, c := range data.VisualData {
		titles[c.Title] = true
		if c.Inner == "" || c.Percentage.Color == "" || c.Percentage.Per == 0 {
			t.Errorf("incomplete card: %+v", c)
		}
	}
	if !titles["CPU"] || !titles["RAM"] {
		t.Errorf("expected CPU and RAM cards, got %v", titles)
	}
	if len(data.Disks.DisksSize) == 0 {
		t.Error("no disks collected")
	}
	if data.Network.Speed == nil || data.Network.Speed.Speed.Upload.Suffix == "" || data.Network.Speed.Traffic == nil {
		t.Errorf("network speed missing: %+v", data.Network.Speed)
	}
	if data.Network.PSTest != nil {
		t.Error("psTest should be hidden when show=false")
	}
	if data.ProcessLoad == nil || data.ProcessLoad.All <= 0 {
		t.Errorf("process load missing: %+v", data.ProcessLoad)
	}
	if len(data.FastFetch) < 4 {
		t.Errorf("fastfetch rows too few: %d", len(data.FastFetch))
	}
	if data.Redis != nil {
		t.Error("redis should be nil by default")
	}
	if data.Background.PreviewURI == "" || len(data.Background.Original) == 0 {
		t.Error("background not resolved")
	}
	if !data.HasChart || len(data.ChartData.CPU) == 0 || len(data.ChartData.RAM) == 0 || len(data.ChartData.Network.Upload) == 0 || len(data.ChartData.DisksIO.ReadSpeed) == 0 {
		t.Errorf("chart data incomplete: %+v", data.ChartData)
	}
	if data.Debug == nil || data.Debug.TotalMS <= 0 || len(data.Debug.Modules) < 5 {
		t.Errorf("debug report incomplete: %+v", data.Debug)
	}
	seenModule := map[string]bool{}
	for _, m := range data.Debug.Modules {
		seenModule[m.Name] = true
	}
	for _, want := range []string{"OtherInfo", "Style", "FsSize", "BotState", "ProcessLoad", "FastFetch", "CPU"} {
		if !seenModule[want] {
			t.Errorf("debug timings missing module %q (have %v)", want, seenModule)
		}
	}

	html, err := e.RenderStatusHTML(data)
	if err != nil {
		t.Fatalf("render full panel: %v", err)
	}
	for _, want := range []string{`data-boxInfo="进程负载"`, `data-boxInfo='FastFetch'`, `data-boxInfo="网络"`, `id="Chart"`, `var chartData = {`, `data-boxInfo="主硬件"`, `data-boxInfo="磁盘"`, `椰奶`} {
		if !strings.Contains(html, want) {
			t.Errorf("full panel HTML missing %q", want)
		}
	}
	if strings.Contains(html, "{{") || strings.Contains(html, "ZgotmplZ") {
		t.Error("full panel HTML contains template artefacts")
	}
	rawReq, _ := json.Marshal(ykit.ScreenshotRequest{HTML: html, Width: 1050, FullPage: true, Type: "jpeg", Quality: 90, WaitUntil: "load", TimeoutSeconds: 30})
	if len(rawReq) >= 8<<20 {
		t.Errorf("full panel screenshot payload exceeds host limit: %d", len(rawReq))
	}
}

func TestCommandMatching(t *testing.T) {
	e := newTestEngine(t)
	msg := func(text string) *ykit.Event {
		return &ykit.Event{Kind: "message", MessageType: "group", Adapter: "onebotv11", BotID: "1", GroupID: "9", UserID: "2", Text: text}
	}
	for _, text := range []string{"#状态", "状态", "#椰奶状态", "椰奶状态", "#状态pro", "#椰奶状态pro", "#状态debug", "#状态prodebug", "#状态debugpro"} {
		if !e.matchState(msg(text)) {
			t.Errorf("expected match for %q", text)
		}
	}
	for _, text := range []string{"#状态x", "#状态prox", "状态图片", "hello", "#状态 debug"} {
		if e.matchState(msg(text)) {
			t.Errorf("unexpected match for %q", text)
		}
	}
	if e.matchState(&ykit.Event{Kind: "notice", Text: "#状态"}) {
		t.Error("notice must not match state command")
	}
	if e.matchState(nil) {
		t.Error("nil event must not match")
	}

	cfg := e.Config()
	cfg.DefaultState = false
	e.UpdateConfig(cfg)
	if e.matchState(msg("#状态")) || e.matchState(msg("状态")) {
		t.Error("default_state=false should hide plain #状态")
	}
	if !e.matchState(msg("#椰奶状态")) || !e.matchState(msg("椰奶状态")) {
		t.Error("explicit #椰奶状态 must still match when default_state=false")
	}
	cfg.NoPro = true
	e.UpdateConfig(cfg)
	if e.matchState(msg("#状态pro")) || e.matchState(msg("#椰奶状态pro")) || e.matchState(msg("#状态prodebug")) {
		t.Error("no_pro=true should hide pro commands")
	}
	if !e.matchState(msg("#椰奶状态")) || !e.matchState(msg("#椰奶状态debug")) {
		t.Error("non-pro commands should still match with no_pro=true")
	}
	if e.matchState(msg("#状态debug")) {
		t.Error("default_state=false should hide plain #状态debug")
	}

	for _, text := range []string{"#椰奶监控", "椰奶监控"} {
		if !e.matchMonitor(msg(text)) {
			t.Errorf("monitor expected match for %q", text)
		}
	}
	for _, text := range []string{"#椰奶监控x", "监控", ""} {
		if e.matchMonitor(msg(text)) {
			t.Errorf("monitor unexpected match for %q", text)
		}
	}
	for _, text := range []string{"#原图", "原图"} {
		if !e.matchOrigImage(msg(text)) {
			t.Errorf("orig expected match for %q", text)
		}
	}
	for _, text := range []string{"#原图x", "原图图片", ""} {
		if e.matchOrigImage(msg(text)) {
			t.Errorf("orig unexpected match for %q", text)
		}
	}
}
