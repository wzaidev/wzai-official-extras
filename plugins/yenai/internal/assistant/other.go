package assistant

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ycommon"
	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ykit"
)

var (
	reImageLink = regexp.MustCompile(`^#获?取直链`)
	reFace      = regexp.MustCompile(`(?i)^#取face$`)
	reOCR       = regexp.MustCompile(`(?i)^#(ocr|提?取文字)`)
	reAvatar    = regexp.MustCompile(`^#?(?:(?:查?看|取)(?:群)?|群)头像`)
	reLogLevel  = regexp.MustCompile(`^#?(?:设置|修改)日志等级`)
	levels      = []string{"trace", "debug", "info", "warn", "fatal", "mark", "error", "off"}
)

func (m *Module) registerOtherCommands() {
	m.rt.Dispatcher.RegisterCommand("assistant.image_link",
		func(ev *ykit.Event) bool { return ev.IsMessage() && reImageLink.MatchString(ev.TrimmedText()) },
		m.cmdImageLink)
	m.rt.Dispatcher.RegisterCommand("assistant.face",
		func(ev *ykit.Event) bool { return ev.IsMessage() && reFace.MatchString(ev.TrimmedText()) },
		m.cmdFace)
	m.rt.Dispatcher.RegisterCommand("assistant.ocr",
		func(ev *ykit.Event) bool { return ev.IsMessage() && reOCR.MatchString(ev.TrimmedText()) },
		m.cmdOCR)
	m.rt.Dispatcher.RegisterCommand("assistant.avatar",
		func(ev *ykit.Event) bool { return ev.IsMessage() && reAvatar.MatchString(ev.TrimmedText()) },
		m.cmdLookAvatar)
	m.rt.Dispatcher.RegisterCommand("assistant.log_level",
		func(ev *ykit.Event) bool { return ev.IsMessage() && reLogLevel.MatchString(ev.TrimmedText()) },
		m.cmdLogLevel)
}

func (m *Module) cmdImageLink(ctx *ykit.Context) {
	ev := ctx.Event
	var quoted *ycommon.QuotedMessage
	if ev.QuoteID != "" {
		if qm, err := ycommon.FetchQuotedMessage(ctx, ev, ev.QuoteID); err == nil {
			quoted = &qm
		} else {
			ctx.Log("warn", "[assistant] get quoted message for link failed: %v", err)
		}
	}
	currentSegs := ycommon.EventSegments(ev)
	files := ycommon.ExtractFiles(currentSegs)
	if quoted != nil && len(files) == 0 {
		files = ycommon.ExtractFiles(quoted.Segments)
	}
	if len(files) > 0 {
		f := files[0]
		link := f.URL
		if link == "" && f.ID != "" {
			params := map[string]any{"file_id": f.ID}
			if ev.GroupID != "" {
				params["group_id"] = ev.GroupID
			}
			raw, _, err := ycommon.CallAPIAny(ctx, ev, []string{"get_group_file_url", "get_file"}, params)
			if err == nil {
				var v any
				if json.Unmarshal(raw, &v) == nil {
					if found, ok := findRawString(v, "url"); ok {
						link = found
					}
				}
			}
		}
		if link == "" {
			link = f.File
		}
		if link == "" {
			link = f.ID
		}
		if link == "" {
			reply(ctx, "❎ 未获取到文件下载链接")
			return
		}
		reply(ctx, "下载链接:\n"+link)
		return
	}

	imgs := ycommon.ExtractImages(currentSegs)
	if quoted != nil {
		if qimgs := ycommon.ExtractImages(quoted.Segments); len(qimgs) > 0 {
			imgs = qimgs
		}
	}
	if len(imgs) == 0 {
		m.pending.Set(ev, &Pending{Kind: "image_link", UserID: userIDOf(ev)})
		reply(ctx, "⚠ 请发送图片")
		return
	}
	m.replyImageLinks(ctx, imgs)
}

func findRawString(v any, keys ...string) (string, bool) {
	switch x := v.(type) {
	case map[string]any:
		for _, k := range keys {
			if val, ok := x[k]; ok {
				if s := strings.TrimSpace(ycommon.AnyToString(val)); s != "" {
					return s, true
				}
			}
		}
		for _, val := range x {
			if s, ok := findRawString(val, keys...); ok {
				return s, true
			}
		}
	case []any:
		for _, val := range x {
			if s, ok := findRawString(val, keys...); ok {
				return s, true
			}
		}
	}
	return "", false
}

func (m *Module) replyImageLinks(ctx *ykit.Context, imgs []ycommon.ImageRef) {
	reply(ctx, fmt.Sprintf("✅ 检测到%d张图片", len(imgs)))
	var lines []string
	for _, img := range imgs {
		val := img.Value()
		if val == "" {
			lines = append(lines, "本地图片（无直链）")
			continue
		}
		if strings.HasPrefix(val, "data:") && len(val) > 4096 {
			lines = append(lines, "本地图片（base64 数据，暂不支持直链）")
			continue
		}
		lines = append(lines, val)
	}
	reply(ctx, strings.Join(lines, "\n"))
}

func (m *Module) cmdFace(ctx *ykit.Context) {
	faces := ycommon.ExtractFaces(ycommon.EventSegments(ctx.Event))
	if len(faces) == 0 {
		reply(ctx, "❎ 表情参数不可为空")
		return
	}
	var parts []string
	for _, f := range faces {
		parts = append(parts, fmt.Sprintf("表情：\nid：%s\n描述：%s", f.ID, f.Text))
	}
	reply(ctx, strings.Join(parts, "\n\n"))
}

func (m *Module) cmdOCR(ctx *ykit.Context) {
	imgs, _, err := m.eventImages(ctx, ctx.Event)
	if err != nil {
		ctx.Log("warn", "[assistant] get quoted image for ocr failed: %v", err)
		reply(ctx, "❎ 获取引用消息失败")
		return
	}
	if len(imgs) == 0 {
		m.pending.Set(ctx.Event, &Pending{Kind: "ocr", UserID: userIDOf(ctx.Event)})
		reply(ctx, "⚠ 请发送图片")
		return
	}
	m.runOCR(ctx, imgs[0])
}

func (m *Module) runOCR(ctx *ykit.Context, ref ycommon.ImageRef) {
	raw, err := ycommon.CallAPI(ctx, ctx.Event, "ocr_image", map[string]any{"image": ref.Value()})
	if err != nil {
		ctx.Log("warn", "[assistant] ocr_image failed: %v", err)
		reply(ctx, "❎ 获取失败,请稍后再试")
		return
	}
	text := extractOCRText(raw)
	if text == "" {
		reply(ctx, "❎ 获取失败,请稍后再试")
		return
	}
	reply(ctx, text)
}

func extractOCRText(raw json.RawMessage) string {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		// Some adapters return a bare string.
		s := strings.TrimSpace(string(raw))
		s = strings.Trim(s, `"`)
		if s != "" && s != "null" {
			return s
		}
		return ""
	}
	var out []string
	collectOCR(v, &out)
	// De-duplicate consecutive identical lines while preserving order.
	seen := map[string]bool{}
	var uniq []string
	for _, s := range out {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		uniq = append(uniq, s)
	}
	return strings.Join(uniq, "\n")
}

func collectOCR(v any, out *[]string) {
	switch x := v.(type) {
	case []any:
		for _, item := range x {
			collectOCR(item, out)
		}
	case string:
		if strings.TrimSpace(x) != "" {
			*out = append(*out, x)
		}
	case map[string]any:
		// wordslist: [{words: "..."}]
		if wl, ok := x["wordslist"]; ok {
			if arr, ok := wl.([]any); ok {
				for _, item := range arr {
					switch it := item.(type) {
					case map[string]any:
						if s, ok := firstString(it, "words", "text", "word"); ok {
							*out = append(*out, s)
						}
					case string:
						*out = append(*out, it)
					}
				}
			}
		}
		// data: [{text: "..."}] or {text: "..."}
		if data, ok := x["data"]; ok {
			switch d := data.(type) {
			case []any:
				for _, item := range d {
					switch it := item.(type) {
					case map[string]any:
						if s, ok := firstString(it, "text", "words", "word"); ok {
							*out = append(*out, s)
						}
					case string:
						*out = append(*out, it)
					}
				}
			case map[string]any:
				if wl, ok := d["wordslist"]; ok {
					collectOCR(map[string]any{"wordslist": wl}, out)
				}
				if s, ok := firstString(d, "text", "words", "word"); ok {
					*out = append(*out, s)
				}
			case string:
				*out = append(*out, d)
			}
		}
		if s, ok := firstString(x, "text"); ok {
			*out = append(*out, s)
		}
		// Recurse into unknown envelopes such as {"result": ...} or {"data": ...}
		for k, val := range x {
			switch k {
			case "wordslist", "text", "status", "retcode", "message", "msg", "error":
				continue
			}
			if k == "data" {
				continue
			}
			collectOCR(val, out)
		}
	}
}

func firstString(m map[string]any, keys ...string) (string, bool) {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			if s := strings.TrimSpace(ycommon.AnyToString(v)); s != "" {
				return s, true
			}
		}
	}
	return "", false
}

func (m *Module) cmdLookAvatar(ctx *ykit.Context) {
	ev := ctx.Event
	text := ev.TrimmedText()
	rest := stripRe(text, reAvatar)
	msgTest := strings.Contains(text, "取")
	if strings.Contains(text, "群") {
		id := rest
		if id == "" {
			id = ev.GroupID
		}
		if id == "" {
			reply(ctx, "❎ 获取头像错误")
			return
		}
		url := ycommon.AvatarURL(id, true)
		if msgTest {
			reply(ctx, url)
		} else {
			replyMsg(ctx, &ykit.OutMessage{Segments: []ykit.OutSegment{ykit.ImageURLSegment(url)}})
		}
		return
	}
	id := rest
	if id == "" {
		id = firstAt(ev)
	}
	if id == "" {
		id = userIDOf(ev)
	}
	if id == "" {
		reply(ctx, "❎ 获取头像错误")
		return
	}
	url := ycommon.AvatarURL(id, false)
	if msgTest {
		reply(ctx, url)
	} else {
		replyMsg(ctx, &ykit.OutMessage{Segments: []ykit.OutSegment{ykit.ImageURLSegment(url)}})
	}
}

func (m *Module) cmdLogLevel(ctx *ykit.Context) {
	if !m.require(ctx, "master", "all") {
		return
	}
	level := strings.ToLower(stripRe(ctx.Event.TrimmedText(), reLogLevel))
	valid := false
	for _, l := range levels {
		if l == level {
			valid = true
			break
		}
	}
	if !valid {
		reply(ctx, "❎ 请输入正确的参数，可选：\ntrace,debug,info,warn,fatal,mark,error,off")
		return
	}
	if m.cfg.StringOr("", "logLevel") == level {
		reply(ctx, fmt.Sprintf("❎ 日志等级已是%s了", level))
		return
	}
	m.cfg.Set(level, "logLevel")
	reply(ctx, fmt.Sprintf("✅ 已将 yenai 插件本地日志等级设置为%s（宿主日志等级暂不支持动态修改）", level))
}
