package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

func convertWecomEvent(cfg InstanceConfig, msg wecomMessageXML, now time.Time) *EventPayload {
	evt := strings.TrimSpace(msg.Event)
	if evt == "" {
		return nil
	}
	lower := strings.ToLower(evt)
	// Template card / button interaction events are surfaced as notice events
	// with the callback keys preserved in data fields.
	if lower != "template_card_event" && lower != "template_card_menu_event" &&
		lower != "button_event" && lower != "click" && lower != "view" &&
		!strings.Contains(lower, "button") {
		return nil
	}
	from := strings.TrimSpace(msg.FromUserName)
	if from == "" {
		return nil
	}
	key := firstNonEmptyStr(msg.EventKey, msg.ButtonKey, msg.SelectedType)
	text := "[" + lower + "事件]"
	if key != "" {
		text += " " + key
	}
	seg := Segment{
		Type: "text",
		Data: map[string]string{
			"text":          text,
			"event":         evt,
			"event_key":     msg.EventKey,
			"button_key":    msg.ButtonKey,
			"card_type":     msg.CardType,
			"task_id":       msg.TaskID,
			"selected_type": msg.SelectedType,
			"response_code": msg.ResponseCode,
		},
	}
	messageID := strings.TrimSpace(msg.MsgID)
	if messageID == "" {
		messageID = fmt.Sprintf("wecom-event-%s-%s-%d", from, lower, now.UnixNano())
	}
	ts := parseInt64Default(msg.CreateTime, now.Unix())
	return &EventPayload{
		Kind:        "notice",
		Type:        "notice." + lower,
		Adapter:     adapterName,
		BotID:       cfg.Name.String(),
		Time:        ts,
		MessageType: "private",
		SubType:     lower,
		UserID:      from,
		MessageID:   messageID,
		Text:        text,
		RawMessage:  text,
		Sender:      SenderInfo{UserID: from, Nickname: from},
		Message:     &Message{Segments: []Segment{seg}, Raw: text},
	}
}

func isKFEventMessage(cfg InstanceConfig, msg wecomMessageXML) bool {
	if !strings.EqualFold(strings.TrimSpace(msg.MsgType), "event") {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(msg.Event), "kf_msg_or_event") {
		return true
	}
	if cfg.KFName != "" && strings.TrimSpace(msg.OpenKfID) == cfg.KFName.String() && strings.TrimSpace(msg.EventToken) != "" {
		return true
	}
	return false
}

func (r *wecomRuntime) kfCursor(openKfID string) string {
	r.kfMu.Lock()
	defer r.kfMu.Unlock()
	return r.kfCursors[openKfID]
}

func (r *wecomRuntime) setKFState(openKfID, cursor, token string) {
	r.kfMu.Lock()
	defer r.kfMu.Unlock()
	if cursor != "" {
		r.kfCursors[openKfID] = cursor
	}
	if token != "" {
		r.kfTokens[openKfID] = token
	}
}

func (r *wecomRuntime) kfToken(openKfID, fallback string) string {
	if strings.TrimSpace(fallback) != "" {
		return strings.TrimSpace(fallback)
	}
	r.kfMu.Lock()
	defer r.kfMu.Unlock()
	return r.kfTokens[openKfID]
}

func mapToStr(m map[string]any, keys ...string) string {
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		switch x := v.(type) {
		case string:
			if strings.TrimSpace(x) != "" {
				return strings.TrimSpace(x)
			}
		case json.Number:
			s := x.String()
			if s != "" {
				return s
			}
		case float64:
			return strconv.FormatInt(int64(x), 10)
		case int:
			return strconv.Itoa(x)
		case int64:
			return strconv.FormatInt(x, 10)
		case bool:
			if x {
				return "true"
			}
		}
	}
	return ""
}

func decodeAnyJSON(raw []byte, out any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	return dec.Decode(out)
}

func convertKFMessage(cfg InstanceConfig, m map[string]any, now time.Time) *EventPayload {
	ext := mapToStr(m, "external_userid", "external_user_id")
	if ext == "" {
		return nil
	}
	openKf := mapToStr(m, "open_kfid")
	if openKf == "" {
		openKf = cfg.KFName.String()
	}
	msgType := strings.ToLower(mapToStr(m, "msgtype"))
	messageID := mapToStr(m, "msgid", "message_id")
	segments := make([]Segment, 0, 1)
	var text string
	switch msgType {
	case "text":
		text = mapToStr(asStringMap(m["text"]), "content")
		segments = append(segments, Segment{Type: "text", Data: map[string]string{"text": text}})
	case "image":
		mediaID := mapToStr(asStringMap(m["image"]), "media_id")
		text = "[图片]"
		segments = append(segments, Segment{Type: "image", Data: map[string]string{"id": mediaID, "media_id": mediaID}})
	case "voice":
		mediaID := mapToStr(asStringMap(m["voice"]), "media_id")
		text = "[语音]"
		segments = append(segments, Segment{Type: "voice", Data: map[string]string{"id": mediaID, "media_id": mediaID}})
	case "video":
		mediaID := mapToStr(asStringMap(m["video"]), "media_id")
		text = "[视频]"
		segments = append(segments, Segment{Type: "video", Data: map[string]string{"id": mediaID, "media_id": mediaID}})
	case "file":
		mediaID := mapToStr(asStringMap(m["file"]), "media_id")
		name := mapToStr(asStringMap(m["file"]), "file_name", "name")
		text = "[文件]"
		if name != "" {
			text += " " + name
		}
		segments = append(segments, Segment{Type: "file", Data: map[string]string{"id": mediaID, "media_id": mediaID, "name": name}})
	case "event":
		evObj := asStringMap(m["event"])
		evt := mapToStr(evObj, "event_type", "event")
		if evt == "" {
			evt = "event"
		}
		text = "[" + evt + "事件]"
		segments = append(segments, Segment{Type: "text", Data: map[string]string{"text": text, "event": evt, "event_type": evt}})
	default:
		if msgType == "" {
			msgType = "unknown"
		}
		text = "[" + msgType + "]"
		segments = append(segments, Segment{Type: "text", Data: map[string]string{"text": text}})
	}
	if messageID == "" {
		messageID = fmt.Sprintf("wecom-kf-%s-%d", ext, now.UnixNano())
	}
	ts := parseInt64Default(mapToStr(m, "send_time", "create_time"), now.Unix())
	kind := "message"
	eventType := ""
	if msgType == "event" {
		kind = "notice"
		eventType = mapToStr(asStringMap(m["event"]), "event_type", "event")
	}
	ev := &EventPayload{
		Kind:        kind,
		Type:        kind + ".private",
		Adapter:     adapterName,
		BotID:       cfg.Name.String(),
		Time:        ts,
		MessageType: "private",
		UserID:      ext,
		MessageID:   messageID,
		Text:        text,
		RawMessage:  text,
		Sender:      SenderInfo{UserID: ext, Nickname: ext},
		Message:     &Message{Segments: segments, Raw: text},
	}
	if kind == "notice" {
		ev.Type = "notice." + strings.ToLower(firstNonEmptyStr(eventType, "event"))
		ev.SubType = strings.ToLower(eventType)
	}
	_ = openKf
	return ev
}

func asStringMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok && m != nil {
		return m
	}
	return map[string]any{}
}

// handleKFSync pulls pending customer-service messages via kf/sync_msg and
// emits them as normal events. Cursor/token are kept per open_kfid.
func (r *wecomRuntime) handleKFSync(parent context.Context, callback wecomMessageXML) {
	openKf := strings.TrimSpace(callback.OpenKfID)
	if openKf == "" {
		openKf = r.cfg.KFName.String()
	}
	if openKf == "" {
		return
	}
	token := r.kfToken(openKf, callback.EventToken)
	r.setKFState(openKf, "", callback.EventToken)
	for page := 0; page < 10; page++ {
		ctx, cancel := context.WithTimeout(parent, wecomHTTPTimeo)
		payload := map[string]any{
			"cursor":    r.kfCursor(openKf),
			"token":     token,
			"limit":     1000,
			"open_kfid": openKf,
		}
		data, err := r.apiJSON(ctx, http.MethodPost, "kf/sync_msg", payload)
		cancel()
		if err != nil {
			r.logf("warn", "kf/sync_msg failed: %v", err)
			return
		}
		if ec := mapToStr(data, "errcode"); ec != "" && ec != "0" {
			r.logf("warn", "kf/sync_msg error: errcode=%s errmsg=%s", ec, mapToStr(data, "errmsg"))
			return
		}
		rawList, _ := data["msg_list"].([]any)
		now := time.Now()
		for _, item := range rawList {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if id := mapToStr(m, "msgid", "message_id"); id != "" && r.isDuplicateKey("kf:"+id) {
				continue
			}
			ev := convertKFMessage(r.cfg, m, now)
			if ev == nil {
				continue
			}
			if r.cfg.DownloadInboundMedia {
				r.attachInboundMedia(ev)
			}
			r.adapter.emitEvent(*ev)
		}
		nextCursor := mapToStr(data, "next_cursor")
		if nextCursor != "" {
			r.setKFState(openKf, nextCursor, token)
		}
		hasMore := mapToStr(data, "has_more")
		if hasMore != "1" && hasMore != "true" || nextCursor == "" {
			return
		}
	}
}

// apiJSON calls a WeCom REST endpoint with the cached access_token and decodes
// the JSON body with UseNumber.
func (r *wecomRuntime) apiJSON(ctx context.Context, method, endpoint string, body any) (map[string]any, error) {
	token, err := r.getAccessToken()
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("access_token", token)
	full := r.apiBase() + endpoint + "?" + q.Encode()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, full, reader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := r.httpClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("wecom api request failed: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponse))
	if err != nil {
		return nil, fmt.Errorf("wecom api read failed: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("wecom api HTTP %d", resp.StatusCode)
	}
	out := map[string]any{}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := decodeAnyJSON(raw, &out); err != nil {
			return nil, fmt.Errorf("wecom api bad response: %w", err)
		}
	}
	return out, nil
}

// downloadMedia fetches inbound media via media/get with a 10 MiB limit.
func (r *wecomRuntime) downloadMedia(mediaID string) ([]byte, string, error) {
	mediaID = strings.TrimSpace(mediaID)
	if mediaID == "" {
		return nil, "", fmt.Errorf("wecom: media_id is required")
	}
	token, err := r.getAccessToken()
	if err != nil {
		return nil, "", err
	}
	q := url.Values{}
	q.Set("access_token", token)
	q.Set("media_id", mediaID)
	endpoint := r.apiBase() + "media/get?" + q.Encode()
	resp, err := r.httpClient().Get(endpoint)
	if err != nil {
		return nil, "", fmt.Errorf("wecom api request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("wecom api HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxMediaBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("wecom api read failed: %w", err)
	}
	if int64(len(raw)) > maxMediaBytes {
		return nil, "", fmt.Errorf("wecom: media too large")
	}
	ct := resp.Header.Get("Content-Type")
	trimmed := bytes.TrimSpace(raw)
	if strings.Contains(strings.ToLower(ct), "json") || bytes.HasPrefix(trimmed, []byte("{")) {
		var respErr wecomAPIResp
		if err := json.Unmarshal(trimmed, &respErr); err == nil && respErr.Errcode != 0 {
			return nil, "", fmt.Errorf("wecom api error: errcode=%d errmsg=%s", respErr.Errcode, respErr.Errmsg)
		}
		return nil, "", fmt.Errorf("wecom api error: unexpected JSON media response")
	}
	if ct == "" {
		ct = "application/octet-stream"
	}
	return raw, ct, nil
}

func (r *wecomRuntime) attachInboundMedia(ev *EventPayload) {
	if ev == nil || ev.Message == nil {
		return
	}
	for i := range ev.Message.Segments {
		seg := &ev.Message.Segments[i]
		if seg.Type != "image" && seg.Type != "voice" && seg.Type != "video" && seg.Type != "file" {
			continue
		}
		mediaID := firstNonEmptyStr(seg.Data["media_id"], seg.Data["id"])
		if mediaID == "" {
			continue
		}
		data, mime, err := r.downloadMedia(mediaID)
		if err != nil {
			r.logf("warn", "download inbound media failed: %v", err)
			continue
		}
		if seg.Attach == nil {
			seg.Attach = &Attachment{ID: mediaID}
		}
		seg.Attach.ID = mediaID
		seg.Attach.Data = data
		seg.Attach.Mime = mime
		seg.Attach.Size = int64(len(data))
		seg.Data["downloaded"] = "true"
	}
}

func base64Of(data []byte) string { return base64.StdEncoding.EncodeToString(data) }
