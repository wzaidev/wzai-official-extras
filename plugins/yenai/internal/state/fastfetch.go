package state

import (
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/mem"

	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ykit"
)

func fmtCountHTML(n int, suffix string) template.HTML {
	if n <= 0 {
		return ""
	}
	return template.HTML(fmt.Sprintf(`%d <span class="suffix">%s</span>`, n, suffix))
}

type contactCounts struct {
	Friends   int
	Groups    int
	Members   int
	FriendsOK bool
	GroupsOK  bool
	MembersOK bool
}

func jsonIDToString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		if x == math.Trunc(x) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case json.Number:
		return x.String()
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	}
	return ""
}

func countOneBotList(raw json.RawMessage) (int, bool) {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return 0, false
	}
	var arr []json.RawMessage
	if err := json.Unmarshal([]byte(s), &arr); err == nil {
		return len(arr), true
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(s), &obj); err == nil {
		for _, key := range []string{"friends", "groups", "members", "list", "data"} {
			if inner, ok := obj[key]; ok {
				var a []json.RawMessage
				if err := json.Unmarshal(inner, &a); err == nil {
					return len(a), true
				}
			}
		}
	}
	return 0, false
}

func extractListIDs(raw json.RawMessage, field string) []string {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return nil
	}
	parse := func(list []json.RawMessage) []string {
		ids := make([]string, 0, len(list))
		for _, item := range list {
			var m map[string]any
			if err := json.Unmarshal(item, &m); err != nil {
				continue
			}
			if id := jsonIDToString(m[field]); id != "" {
				ids = append(ids, id)
			}
		}
		return ids
	}
	var arr []json.RawMessage
	if err := json.Unmarshal([]byte(s), &arr); err == nil {
		return parse(arr)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(s), &obj); err == nil {
		for _, key := range []string{"groups", "friends", "list", "data"} {
			if inner, ok := obj[key]; ok {
				var a []json.RawMessage
				if err := json.Unmarshal(inner, &a); err == nil {
					return parse(a)
				}
			}
		}
	}
	return nil
}

// botContactCounts tries host.api get_friend_list / get_group_list (and a
// single-group get_group_member_list) with a short timeout, cached 60s. On
// failure the caller falls back to counts observed from events.
func (e *Engine) botContactCounts(adapter, botID string) contactCounts {
	key := adapter + "|" + botID
	if e.contactsCache != nil {
		if v, ok := e.contactsCache.Get(key); ok {
			if cc, ok := v.(contactCounts); ok {
				return cc
			}
		}
	}
	cc := contactCounts{}
	if adapter != "" && botID != "" && e.host != nil && e.host.DefaultTimeout() > 0 {
		const apiTimeout = 1000 * time.Millisecond
		var wg sync.WaitGroup
		var groupsRaw json.RawMessage
		var groupsErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			raw, err := e.host.APICallTimeout(adapter, botID, "get_friend_list", map[string]any{}, apiTimeout)
			if err == nil {
				if n, ok := countOneBotList(raw); ok {
					cc.Friends = n
					cc.FriendsOK = true
				}
			}
		}()
		go func() {
			defer wg.Done()
			raw, err := e.host.APICallTimeout(adapter, botID, "get_group_list", map[string]any{}, apiTimeout)
			groupsRaw, groupsErr = raw, err
			if err == nil {
				if n, ok := countOneBotList(raw); ok {
					cc.Groups = n
					cc.GroupsOK = true
				}
			}
		}()
		wg.Wait()
		if groupsErr == nil {
			if ids := extractListIDs(groupsRaw, "group_id"); len(ids) == 1 {
				if raw, err := e.host.APICallTimeout(adapter, botID, "get_group_member_list", map[string]any{"group_id": ids[0]}, apiTimeout); err == nil {
					if n, ok := countOneBotList(raw); ok {
						cc.Members = n
						cc.MembersOK = true
					}
				}
			}
		}
	}
	if e.contactsCache != nil {
		e.contactsCache.Set(key, cc, 60*time.Second)
	}
	return cc
}

func isNumericID(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// fetchImagePreviewURI downloads an image (5s timeout) and returns a
// downscaled data URI, cached in avatarCache.
func (e *Engine) fetchImagePreviewURI(url string, maxWidth int) (string, bool) {
	key := fmt.Sprintf("%s|%d", url, maxWidth)
	if e.avatarCache != nil {
		if v, ok := e.avatarCache.Get(key); ok {
			if s, ok := v.(string); ok {
				return s, s != ""
			}
			return "", false
		}
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		if e.avatarCache != nil {
			e.avatarCache.Set(key, "", 30*time.Second)
		}
		return "", false
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if e.avatarCache != nil {
			e.avatarCache.Set(key, "", 30*time.Second)
		}
		return "", false
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 5<<20))
	if err != nil || len(data) == 0 {
		if e.avatarCache != nil {
			e.avatarCache.Set(key, "", 30*time.Second)
		}
		return "", false
	}
	mime := detectImageMime(data)
	uri := ""
	if preview, pmime, ok := makePreviewJPEG(data, maxWidth, 80); ok {
		uri = dataURI(pmime, preview)
	} else {
		uri = dataURI(mime, data)
	}
	if e.avatarCache != nil {
		e.avatarCache.Set(key, uri, time.Hour)
	}
	return uri, true
}

// collectBots builds the BotStatusList cards. It prefers host.runtimeInfo bots
// and falls back to the current event's bot when runtimeInfo is unavailable.
func (e *Engine) collectBots(ev *ykit.Event, cfg StateConfig, isPro bool) []BotCard {
	var bots []ykit.RuntimeBot
	rt := e.runtimeInfo()
	if rt != nil && len(rt.Bots) > 0 {
		bots = make([]ykit.RuntimeBot, len(rt.Bots))
		copy(bots, rt.Bots)
	}
	if len(bots) == 0 {
		if ev == nil || (ev.BotID == "" && ev.Adapter == "") {
			return nil
		}
		bots = []ykit.RuntimeBot{{BotID: ev.BotID, Adapter: ev.Adapter, Online: true}}
	}
	uptime := 0.0
	if rt != nil {
		uptime = rt.UptimeSeconds
	}
	if uptime <= 0 && !e.startedAt.IsZero() {
		uptime = time.Since(e.startedAt).Seconds()
	}
	var snap ykit.StatsSnapshot
	if e.rt != nil && e.rt.Stats != nil {
		snap = e.rt.Stats.Snapshot()
	}
	defaultAvatar := e.assets.defaultAvatarURI()

	cards := make([]BotCard, 0, len(bots))
	for _, bot := range bots {
		avatar := defaultAvatar
		if cfg.AvatarDownloader && isNumericID(bot.BotID) {
			if uri, ok := e.fetchImagePreviewURI("https://q1.qlogo.cn/g?b=qq&s=0&nk="+strings.TrimSpace(bot.BotID), 256); ok {
				avatar = uri
			}
		}
		status := 31
		if bot.Online {
			status = 11
		}
		nickname := strings.TrimSpace(bot.Nickname)
		if nickname == "" {
			if strings.TrimSpace(bot.BotID) != "" {
				nickname = bot.BotID
			} else {
				nickname = "未知"
			}
		}
		platform := strings.TrimSpace(bot.Adapter)
		if platform == "" {
			platform = "wzai"
		}

		cc := e.botContactCounts(bot.Adapter, bot.BotID)
		friends, groups, members := 0, 0, 0
		if e.rt != nil && e.rt.Stats != nil {
			friends, groups, members = e.rt.Stats.ObservedContacts(bot.BotID)
		}
		if cc.FriendsOK {
			friends = cc.Friends
		}
		if cc.GroupsOK {
			groups = cc.Groups
		}
		if cc.MembersOK {
			members = cc.Members
		}

		sent, recv, shots := snap.Sent, snap.Recv, snap.Screenshot
		if bot.BotID != "" {
			if bc, ok := snap.Bots[bot.BotID]; ok {
				sent, recv, shots = bc.Sent, bc.Recv, bc.Screenshot
			} else {
				sent, recv, shots = 0, 0, 0
			}
		}

		cards = append(cards, BotCard{
			AvatarPath: template.URL(avatar),
			Nickname:   nickname,
			Status:     status,
			BotVersion: "wzai",
			Platform:   platform,
			BotRunTime: FormatDuration(int64(uptime), false),
			CountContacts: []IconValue{
				{Icon: "friend", Value: fmtCountHTML(friends, "好友")},
				{Icon: "group", Value: fmtCountHTML(groups, "群组")},
				{Icon: "groupMember", Value: fmtCountHTML(members, "群员")},
			},
			MessageCount: []IconValue{
				{Icon: "sent", Value: fmtCountHTML(int(sent), "发")},
				{Icon: "recv", Value: fmtCountHTML(int(recv), "收")},
				{Icon: "screenshot", Value: fmtCountHTML(int(shots), "图片")},
			},
		})
	}
	return cards
}

func currentShellName() string {
	if s := strings.TrimSpace(os.Getenv("SHELL")); s != "" {
		return filepath.Base(s)
	}
	if s := strings.TrimSpace(os.Getenv("COMSPEC")); s != "" {
		return filepath.Base(s)
	}
	if runtime.GOOS == "windows" {
		return "cmd.exe"
	}
	return "sh"
}

// collectFastFetch builds the FastFetch-style system info rows from Go
// collectors (no external fastfetch binary required).
func (e *Engine) collectFastFetch(cfg StateConfig, isPro bool) []FastFetchItem {
	if !cfg.ShowFastFetchEnabled(isPro) {
		return nil
	}
	items := make([]FastFetchItem, 0, 12)
	add := func(color, glyph, key, value string) {
		value = strings.TrimSpace(value)
		if value == "" {
			return
		}
		items = append(items, FastFetchItem{
			Icon:  &FastFetchIcon{Color: color, Icon: glyph},
			Key:   key,
			Value: value,
		})
	}

	var hi *host.InfoStat
	if h, err := host.Info(); err == nil {
		hi = h
	}
	osValue := ""
	if hi != nil {
		osValue = strings.TrimSpace(hi.OS)
		if osValue == "" {
			osValue = strings.TrimSpace(strings.Join(nonEmptyStrings(hi.Platform, hi.PlatformVersion), " "))
		}
	}
	add("#6670F6", "▣", "操作系统", osValue)
	if hi != nil {
		add("#6640F6", "◈", "内核", hi.KernelVersion)
	}
	hostname := ""
	if hn, err := os.Hostname(); err == nil {
		hostname = hn
	}
	if hostname == "" && hi != nil {
		hostname = hi.Hostname
	}
	add("#AFCD9C", "▸", "主机名", hostname)

	model, cores := e.cpuDetails()
	add("#95959B", "●", "处理器", strings.TrimSpace(model+" "+cores))

	if vm, err := mem.VirtualMemory(); err == nil && vm != nil && vm.Total > 0 {
		add("#788760", "▤", "内存", FormatFileSize(float64(vm.Total)))
	}

	if parts, err := disk.Partitions(false); err == nil && len(parts) > 0 {
		total := 0.0
		count := 0
		seen := map[string]bool{}
		for _, p := range parts {
			if p.Mountpoint == "" {
				continue
			}
			if runtime.GOOS == "windows" && !windowsPath.MatchString(p.Mountpoint) {
				continue
			}
			usage, uerr := disk.Usage(p.Mountpoint)
			if uerr != nil || usage == nil || usage.Total == 0 {
				continue
			}
			key := fmt.Sprintf("%d|%d", usage.Total, usage.Used)
			if seen[key] {
				continue
			}
			seen[key] = true
			total += float64(usage.Total)
			count++
		}
		if count > 0 {
			add("#776FA4", "▥", "磁盘", fmt.Sprintf("%s / %d 个分区", FormatFileSize(total), count))
		}
	}

	add("#20B2AA", "»", "终端", currentShellName())

	pluginCount, adapterCount := 0, 0
	if rt := e.runtimeInfo(); rt != nil {
		pluginCount = rt.PluginTotal()
		adapterCount = rt.AdapterTotal()
	}
	add("#F4A460", "◆", "插件 / 适配器", fmt.Sprintf("%d / %d", pluginCount, adapterCount))
	add("#7C92CE", "◎", "Go 运行时", runtime.Version())

	uptime := 0.0
	if hi != nil {
		uptime = float64(hi.Uptime)
	}
	if uptime <= 0 {
		if up, err := host.Uptime(); err == nil {
			uptime = float64(up)
		}
	}
	add("#FF69B4", "■", "运行时长", FormatDuration(int64(uptime), true))
	return items
}

func nonEmptyStrings(vals ...string) []string {
	out := make([]string, 0, len(vals))
	for _, v := range vals {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}
